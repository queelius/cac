package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/server"
	"github.com/queelius/ntmux/internal/tmux"
)

func TestCLICommands(t *testing.T) {
	cfg := config.Default()
	cfg.TmuxConf = t.TempDir() + "/tmux.conf"
	runner := tmux.NewExecRunner(cfg, false)
	client := tmux.NewClient(cfg, runner)

	runCLI := func(args ...string) (int, string, string) {
		var outBuf, errBuf bytes.Buffer
		app := &App{
			Cfg:    cfg,
			Client: client,
			Out:    &outBuf,
			Err:    &errBuf,
		}
		code := app.Dispatch(context.Background(), args)
		return code, outBuf.String(), errBuf.String()
	}

	if code, out, _ := runCLI("version"); code != 0 || !strings.Contains(out, "ntmux ") {
		t.Fatalf("unexpected version: code=%d out=%q", code, out)
	}
	if code, out, _ := runCLI("help"); code != 0 || !strings.Contains(out, "serve [--listen") {
		t.Fatalf("unexpected help: code=%d out=%q", code, out)
	}
	if code, out, _ := runCLI("config", "path"); code != 0 || !strings.Contains(out, "socket:") {
		t.Fatalf("unexpected config path: code=%d out=%q", code, out)
	}
	if code, out, _ := runCLI("config", "tmux"); code != 0 || !strings.Contains(out, "window-size latest") {
		t.Fatalf("unexpected config tmux: code=%d", code)
	}
	if code, out, _ := runCLI("themes"); code != 0 || !strings.Contains(out, "gruvbox-dark") {
		t.Fatalf("unexpected themes: code=%d out=%q", code, out)
	}
	if code, out, _ := runCLI("token"); code != 0 || len(strings.TrimSpace(out)) != 64 {
		t.Fatalf("expected 64-hex-char token, got code=%d out=%q", code, out)
	}
	// Fail-closed: refuse binding non-loopback without token!
	if code, _, errOut := runCLI("serve", "--listen", "0.0.0.0:7682"); code != 2 || !strings.Contains(errOut, "REFUSING") {
		t.Fatalf("expected fail-closed refusal on 0.0.0.0 without token, got code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI("bogus"); code != 2 || !strings.Contains(errOut, "plain 'tmux'") {
		t.Fatalf("expected exit 2 pointing to plain tmux, got code=%d err=%q", code, errOut)
	}
}

func TestVersionReflectsServerVersion(t *testing.T) {
	cfg := config.Default()
	cfg.Socket = "test-sock"
	runVersion := func(arg string) (int, string) {
		var outBuf, errBuf bytes.Buffer
		app := &App{Cfg: cfg, Out: &outBuf, Err: &errBuf}
		return app.Dispatch(context.Background(), []string{arg}), outBuf.String()
	}

	if server.Version == "" {
		t.Fatal("server.Version should not be empty")
	}
	for _, arg := range []string{"version", "--version"} {
		code, out := runVersion(arg)
		want := "ntmux " + server.Version + " "
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("%s: expected %q in output, got code=%d out=%q", arg, want, code, out)
		}
	}

	orig := server.Version
	t.Cleanup(func() { server.Version = orig })
	server.Version = "9.8.7-test"

	for _, arg := range []string{"version", "--version"} {
		code, out := runVersion(arg)
		want := "ntmux 9.8.7-test "
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("%s (injected): expected %q in output, got code=%d out=%q", arg, want, code, out)
		}
	}
}

func TestServeFailClosedHTTPS(t *testing.T) {
	strongToken := "0123456789abcdef0123456789abcdef"

	parse := func(args ...string) (int, string) {
		var outBuf, errBuf bytes.Buffer
		app := &App{
			Cfg: config.Default(),
			Out: &outBuf,
			Err: &errBuf,
		}
		_, code := app.parseAndValidateServe(args)
		return code, errBuf.String()
	}

	// Loopback without token and without TLS is allowed (zero-friction local/proxy bind).
	if code, errOut := parse("--listen", "127.0.0.1:7682"); code != 0 {
		t.Fatalf("expected loopback without token/TLS to succeed, got code=%d err=%q", code, errOut)
	}

	// Non-loopback with token but no TLS is refused via both parseAndValidateServe and Dispatch.
	{
		var outBuf, errBuf bytes.Buffer
		app := &App{Cfg: config.Default(), Out: &outBuf, Err: &errBuf}
		code := app.Dispatch(context.Background(), []string{"serve", "--listen", "0.0.0.0:7682", "--token", strongToken})
		errOut := errBuf.String()
		if code != 2 || !strings.Contains(errOut, "REFUSING") || !strings.Contains(errOut, "--tls-cert") || !strings.Contains(errOut, "--insecure-http") {
			t.Fatalf("expected non-loopback plaintext HTTP refusal with remediation paths, got code=%d err=%q", code, errOut)
		}
	}

	// Non-loopback with --insecure-no-auth alone still refuses plaintext HTTP.
	if code, errOut := parse("--listen", "0.0.0.0:7682", "--insecure-no-auth"); code != 2 || !strings.Contains(errOut, "--insecure-http") {
		t.Fatalf("expected --insecure-no-auth alone to still require TLS or --insecure-http, got code=%d err=%q", code, errOut)
	}

	// Non-loopback with token + --insecure-http is allowed.
	if code, errOut := parse("--listen", "0.0.0.0:7682", "--token", strongToken, "--insecure-http"); code != 0 {
		t.Fatalf("expected non-loopback with token + --insecure-http to succeed, got code=%d err=%q", code, errOut)
	}

	// Non-loopback with token + TLS cert & key is allowed.
	if code, errOut := parse("--listen", "0.0.0.0:7682", "--token", strongToken, "--tls-cert", "/tmp/c.pem", "--tls-key", "/tmp/k.pem"); code != 0 {
		t.Fatalf("expected non-loopback with token + TLS to succeed, got code=%d err=%q", code, errOut)
	}

	// Partial TLS config is refused even on loopback.
	if code, errOut := parse("--listen", "127.0.0.1:7682", "--tls-cert", "/tmp/c.pem"); code != 2 || !strings.Contains(errOut, "both --tls-cert and --tls-key") {
		t.Fatalf("expected partial TLS refusal, got code=%d err=%q", code, errOut)
	}
}
