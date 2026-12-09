package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/meta"
	"github.com/queelius/ntmux/internal/tmux"
)

func TestCLIEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}

	sock := fmt.Sprintf("cac-cli-%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	cfg := config.Default()
	cfg.Socket = sock
	cfg.TmuxConf = t.TempDir() + "/tmux.conf"

	runner := tmux.NewExecRunner(cfg, false)
	client := tmux.NewClient(cfg, runner)
	client.Meta = meta.Open(t.TempDir() + "/meta.json")

	t.Cleanup(func() {
		_, _, _ = runner.Run(context.Background(), "local", nil, "kill-server")
	})

	runCLI := func(stdin string, args ...string) (int, string, string) {
		var outBuf, errBuf bytes.Buffer
		app := &App{
			Cfg:    cfg,
			Client: client,
			In:     strings.NewReader(stdin),
			Out:    &outBuf,
			Err:    &errBuf,
			IsTTY:  func() bool { return false },
		}
		code := app.Dispatch(context.Background(), args)
		return code, outBuf.String(), errBuf.String()
	}

	// Create detached shell session.
	code, out, errOut := runCLI("", "new", "-d", "--name", "cli-test", "--dir", t.TempDir(), "--", "/bin/sh")
	if code != 0 || strings.TrimSpace(out) != "cli-test" {
		t.Fatalf("cac new failed: code=%d out=%q err=%q", code, out, errOut)
	}

	// Send via stdin pipe.
	code, _, errOut = runCLI("echo CLI_PIPE_OK\n", "send", "cli-test")
	if code != 0 {
		t.Fatalf("cac send failed: code=%d err=%q", code, errOut)
	}

	// Peek screen until marker appears.
	var peekOut string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		code, peekOut, _ = runCLI("", "peek", "cli-test", "-n", "40")
		if code == 0 && strings.Contains(peekOut, "CLI_PIPE_OK") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(peekOut, "CLI_PIPE_OK") {
		t.Fatalf("cac peek missing marker: %q", peekOut)
	}

	// Mark status waiting and verify ls --json and cac next.
	code, _, errOut = runCLI("", "status", "waiting", "cli-test")
	if code != 0 {
		t.Fatalf("cac status failed: code=%d err=%q", code, errOut)
	}
	code, lsJSON, errOut := runCLI("", "ls", "--json")
	if code != 0 {
		t.Fatalf("cac ls --json failed: code=%d err=%q", code, errOut)
	}
	var sessions []tmux.Session
	if err := json.Unmarshal([]byte(lsJSON), &sessions); err != nil || len(sessions) != 1 || sessions[0].Status != tmux.StatusWaiting {
		t.Fatalf("unexpected ls --json: %s (err=%v)", lsJSON, err)
	}
	if code, nextOut, _ := runCLI("", "next"); code != 0 || strings.TrimSpace(nextOut) != "cli-test" {
		t.Fatalf("cac next failed: code=%d out=%q", code, nextOut)
	}

	// Verify trailing flags and -n shorthand work (e.g. `cac new shell <dir> -d -n cli-test`).
	code, out2, errOut := runCLI("", "new", "shell", t.TempDir(), "-d", "-n", "cli-test")
	if code != 0 || strings.TrimSpace(out2) != "cli-test-2" {
		t.Fatalf("expected auto-deduped cli-test-2, got code=%d out=%q err=%q", code, out2, errOut)
	}

	// Pin, note, and log commands.
	if code, _, errOut := runCLI("", "pin", "cli-test"); code != 0 {
		t.Fatalf("cac pin failed: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI("", "note", "cli-test", "testing", "note"); code != 0 {
		t.Fatalf("cac note failed: code=%d err=%q", code, errOut)
	}
	if code, logOut, errOut := runCLI("", "log", "cli-test", "-n", "100"); code != 0 || logOut == "" {
		t.Fatalf("cac log failed: code=%d err=%q", code, errOut)
	}

	// Rename cli-test-2 -> my-feature.
	code, renOut, errOut := runCLI("", "rename", "cli-test-2", "my-feature")
	if code != 0 || strings.TrimSpace(renOut) != "my-feature" {
		t.Fatalf("cac rename failed: code=%d out=%q err=%q", code, renOut, errOut)
	}

	// Test wait (matches waiting immediately) & keys & restart.
	if code, _, errOut := runCLI("", "wait", "cli-test", "--for", "waiting", "--timeout", "3"); code != 0 {
		t.Fatalf("cac wait failed: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI("", "keys", "cli-test", "C-c"); code != 0 {
		t.Fatalf("cac keys failed: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI("", "restart", "cli-test"); code != 0 {
		t.Fatalf("cac restart failed: code=%d err=%q", code, errOut)
	}

	// Cheatsheet, config path & version.
	if code, cs, _ := runCLI("", "cheatsheet"); code != 0 || !strings.Contains(cs, "Alt-g") {
		t.Fatalf("unexpected cheatsheet: code=%d", code)
	}
	if code, ver, _ := runCLI("", "version"); code != 0 || !strings.Contains(ver, "ntmux ") {
		t.Fatalf("unexpected version: code=%d out=%q", code, ver)
	}

	// Kill both sessions.
	if code, _, errOut := runCLI("", "kill", "cli-test", "my-feature"); code != 0 {
		t.Fatalf("cac kill failed: code=%d err=%q", code, errOut)
	}
}
