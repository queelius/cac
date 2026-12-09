package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/queelius/ntmux/internal/config"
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
