package tmux

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/queelius/ntmux/internal/config"
)

func TestValidHost(t *testing.T) {
	for host, want := range map[string]bool{
		"devbox":                   true,
		"alex@gpu-01.example.edu":  true,
		"10.0.0.5":                 true,
		"[fe80::1%eth0]":           false, // must not start with punctuation; use a [hosts] alias
		"fe80::1%eth0":             true,
		"-oProxyCommand=id>/tmp/x": false,
		"-E/tmp/x":                 false,
		"host -oProxyCommand=id":   false,
		"host;id":                  false,
		"host$(id)":                false,
		"":                         false,
		strings.Repeat("a", 254):   false,
	} {
		if got := ValidHost(host); got != want {
			t.Errorf("ValidHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestRunRefusesOptionLikeAndUnlistedHosts(t *testing.T) {
	cfg := config.Default()
	r := NewExecRunner(cfg, false)

	_, _, err := r.Run(context.Background(), "-oProxyCommand=touch /tmp/ntmux-should-not-exist", nil, "list-panes")
	if err == nil || !strings.Contains(err.Error(), "invalid host name") {
		t.Fatalf("expected invalid host error, got %v", err)
	}
	cmd, _ := r.AttachCommand("-oProxyCommand=id", "x", false)
	if filepath.Base(cmd.Path) == "ssh" {
		t.Fatalf("AttachCommand must not run ssh for an option-like host: %v", cmd.Args)
	}

	// A well-formed host still reaches ssh, with "--" in front of the destination.
	c := r.buildExec(context.Background(), "alex@devbox", "list-panes")
	args := strings.Join(c.Args, " ")
	if !strings.Contains(args, " -- alex@devbox tmux ") {
		t.Fatalf("expected `-- alex@devbox` in ssh argv, got: %s", args)
	}
	ac, _ := r.AttachCommand("alex@devbox", "x", false)
	if !strings.Contains(strings.Join(ac.Args, " "), " -- alex@devbox ") {
		t.Fatalf("expected `--` in attach argv, got: %v", ac.Args)
	}

	cfg.StrictHosts = true
	cfg.Hosts = map[string]config.HostConfig{"gpu": {SSHTarget: "alex@gpu-01"}}
	if _, _, err := r.Run(context.Background(), "somewhere-else", nil, "list-panes"); err == nil || !strings.Contains(err.Error(), "strict_hosts") {
		t.Fatalf("expected strict_hosts refusal, got %v", err)
	}
	if err := r.checkHost("gpu"); err != nil {
		t.Fatalf("configured host refused: %v", err)
	}
}

func TestEscapeTmuxArgs(t *testing.T) {
	got := escapeTmuxArgs([]string{"send-keys", "x", ";", "run-shell", "id;", `already\;`, "a;b"})
	want := []string{"send-keys", "x", `\;`, "run-shell", `id\;`, `already\\;`, "a;b"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("escapeTmuxArgs = %q, want %q", got, want)
	}
}

// A ";" key must be typed into the pane, not start a second tmux command.
func TestSendKeysCannotChainTmuxCommands(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	cfg := config.Default()
	cfg.Socket = "ntmux-sep-test-" + time.Now().Format("150405.000000")
	cfg.TmuxConf = t.TempDir() + "/tmux.conf"
	r := NewExecRunner(cfg, false)
	c := NewClient(cfg, r)
	t.Cleanup(func() { _, _, _ = r.Run(context.Background(), "local", nil, "kill-server") })

	ctx := context.Background()
	if _, err := c.NewSession(ctx, NewOptions{Name: "sep", Cmd: []string{"cat"}, Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "marker")
	ref := SessionRef{Name: "sep", Host: "local"}
	if err := c.SendKeys(ctx, ref, "x", ";", "run-shell", "touch "+marker); err != nil {
		t.Fatalf("send-keys: %v", err)
	}
	if err := c.SendKeys(ctx, ref, "-l", "y;"); err != nil {
		t.Fatalf("send-keys with dash-leading key: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("run-shell executed: a ';' key chained a second tmux command")
	}
	if err := c.SelectPane(ctx, ref, "sep"); err == nil {
		t.Fatal("SelectPane accepted a non-pane target")
	}
	if err := c.KillPane(ctx, ref, "{last}"); err == nil {
		t.Fatal("KillPane accepted a non-pane target")
	}
}
