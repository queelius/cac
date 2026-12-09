package tmux

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/meta"
)

func TestParseRefAndSanitize(t *testing.T) {
	local := ParseRef("myrepo-claude")
	if local.Name != "myrepo-claude" || local.Host != "local" || local.String() != "myrepo-claude" {
		t.Fatalf("unexpected local ref: %+v", local)
	}
	remote := ParseRef("train-codex@gpu01")
	if remote.Name != "train-codex" || remote.Host != "gpu01" || remote.String() != "train-codex@gpu01" {
		t.Fatalf("unexpected remote ref: %+v", remote)
	}

	if got := SanitizeName("foo/bar:baz.qux @ 123"); got != "foo-bar-baz-qux-123" {
		t.Fatalf("unexpected sanitized name: %q", got)
	}
	if got := SanitizeName("   "); got != "session" {
		t.Fatalf("expected fallback 'session', got %q", got)
	}
}

func TestShellQuote(t *testing.T) {
	if got := ShellQuote("simple-arg_1.2"); got != "simple-arg_1.2" {
		t.Fatalf("unexpected quote: %q", got)
	}
	if got := ShellQuote("it's a $test; rm -rf"); got != `'it'\''s a $test; rm -rf'` {
		t.Fatalf("unexpected quote: %q", got)
	}
}

func TestClassifyStatus(t *testing.T) {
	now := time.Unix(1000, 0)

	if st := ClassifyStatus(true, "working", 1000, 1000, "thinking...", now); st != StatusExited {
		t.Fatalf("expected exited when paneDead, got %s", st)
	}
	if st := ClassifyStatus(false, "waiting", 1000, 999, "normal text", now); st != StatusWaiting {
		t.Fatalf("expected explicit hook waiting, got %s", st)
	}
	if st := ClassifyStatus(false, "", 0, 980, "Do you want to proceed? [y/N]", now); st != StatusWaiting {
		t.Fatalf("expected heuristic waiting, got %s", st)
	}
	if st := ClassifyStatus(false, "", 0, 980, "⠋ Thinking... (Esc to interrupt)", now); st != StatusWorking {
		t.Fatalf("expected heuristic working, got %s", st)
	}
	if st := ClassifyStatus(false, "", 0, 999, "$ ", now); st != StatusWorking {
		t.Fatalf("expected recent activity working, got %s", st)
	}
	if st := ClassifyStatus(false, "", 0, 950, "$ ", now); st != StatusIdle {
		t.Fatalf("expected idle, got %s", st)
	}
}

func TestTailPreviewFiltersChromeAndDetectsRemoteURL(t *testing.T) {
	sample := `
Some actual summary line about the proof.
Let me know if you want to revise any post.
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
? for shortcuts                                 auto · Gemini 4 Neon · high
`
	tail := TailPreview(sample, 2)
	if len(tail) != 2 || tail[1] != "Let me know if you want to revise any post." {
		t.Fatalf("expected meaningful tail lines, got %#v", tail)
	}

	withURL := "Remote control active: https://claude.ai/code/session_01ABC123.\nReady.\n"
	if got := DetectRemoteURL(withURL); got != "https://claude.ai/code/session_01ABC123" {
		t.Fatalf("expected claude remote URL, got %q", got)
	}
}

func TestCleanTranscriptPreservesWrappedDisplayMath(t *testing.T) {
	raw := `Here is a long wrapped equation:
$$
  \sum_{n=1}^{\infty} \frac{1}{n^2}
  + x_1 - x_2 - x_3 - x_4
  = \frac{\pi^2}{6}
$$
────────────────────────────────────────────────────────
? for shortcuts
`
	cleaned := CleanTranscript(raw)
	if !strings.Contains(cleaned, `x_1 - x_2 - x_3 - x_4`) {
		t.Fatalf("CleanTranscript dropped math line with hyphens/underscores:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, `$$`) || strings.Contains(cleaned, "? for shortcuts") {
		t.Fatalf("unexpected cleaned transcript:\n%s", cleaned)
	}
}

type countingRunner struct {
	activity     int64
	captureCount atomic.Int32
}

func (r *countingRunner) Run(_ context.Context, _ string, _ io.Reader, args ...string) (string, string, error) {
	if len(args) > 0 && args[0] == "list-panes" {
		fields := []string{
			"demo", "1", "bash", "1", "%0", "1", "1", "", "/tmp", "bash", "0", "0",
			"1000", fmt.Sprintf("%d", r.activity), "0", "", "", "", "", "", "0", "", "", "", "120", "40",
		}
		return strings.Join(fields, fieldSep) + "\n", "", nil
	}
	if len(args) > 0 && args[0] == "capture-pane" {
		r.captureCount.Add(1)
		return "hello world\n", "", nil
	}
	return "", "", nil
}
func (r *countingRunner) AttachCommand(_, _ string, _ bool) (*exec.Cmd, bool) { return nil, false }
func (r *countingRunner) ShellCommand(_ string, _ ...string) string           { return "" }

func TestScreenCacheSkipsIdleCapture(t *testing.T) {
	cfg := config.Default()
	cr := &countingRunner{activity: 1000}
	client := NewClient(cfg, cr)
	client.Meta = meta.Open(t.TempDir() + "/meta.json")
	client.Now = func() time.Time { return time.Unix(1050, 0) }

	// First call captures pane once.
	if _, err := client.ListSessions(context.Background(), "local", true); err != nil {
		t.Fatal(err)
	}
	if got := cr.captureCount.Load(); got != 1 {
		t.Fatalf("expected 1 capture on first call, got %d", got)
	}

	// Second call with unchanged activity hits cache -> still 1 capture!
	if _, err := client.ListSessions(context.Background(), "local", true); err != nil {
		t.Fatal(err)
	}
	if got := cr.captureCount.Load(); got != 1 {
		t.Fatalf("expected cache hit (still 1 capture), got %d", got)
	}

	// Activity advances -> triggers fresh capture.
	cr.activity = 1051
	if _, err := client.ListSessions(context.Background(), "local", true); err != nil {
		t.Fatal(err)
	}
	if got := cr.captureCount.Load(); got != 2 {
		t.Fatalf("expected 2 captures after activity change, got %d", got)
	}
}

func TestIntegrationTmuxLifecycle(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}

	sock := fmt.Sprintf("cac-test-%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	cfg := config.Default()
	cfg.Socket = sock
	cfg.TmuxConf = t.TempDir() + "/tmux.conf"

	runner := NewExecRunner(cfg, false)
	client := NewClient(cfg, runner)
	client.Meta = meta.Open(t.TempDir() + "/meta.json")
	ctx := context.Background()

	t.Cleanup(func() {
		_, _, _ = runner.Run(context.Background(), "local", nil, "kill-server")
	})

	// Empty server should return empty slice without error.
	initial, err := client.ListSessions(ctx, "local", true)
	if err != nil {
		t.Fatalf("ListSessions on empty server failed: %v", err)
	}
	if len(initial) != 0 {
		t.Fatalf("expected 0 sessions, got %d", len(initial))
	}

	// Spawn a shell session.
	sess, err := client.NewSession(ctx, NewOptions{
		Name:  "demo",
		Agent: "shell",
		Cwd:   t.TempDir(),
		Cmd:   []string{"/bin/sh"},
		Note:  "integration test",
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if sess.ID != "demo" || sess.Agent == "" || sess.Agent == "shell" || sess.Note != "integration test" {
		t.Fatalf("expected dynamic command for shell session, got: %+v", sess)
	}

	// Send text containing quotes & shell tokens safely via load-buffer/paste-buffer.
	ref := ParseRef("demo")
	if err := client.SendText(ctx, ref, `echo "CAC_INTEGRATION_OK_42"`, true); err != nil {
		t.Fatalf("SendText failed: %v", err)
	}

	// Poll screen until marker appears.
	var screen string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		screen, err = client.CapturePane(ctx, ref, 50, false)
		if err == nil && strings.Contains(screen, "CAC_INTEGRATION_OK_42") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(screen, "CAC_INTEGRATION_OK_42") {
		t.Fatalf("expected marker in screen output, got:\n%s", screen)
	}

	// Explicit status hook.
	if err := client.SetStatus(ctx, ref, StatusWaiting); err != nil {
		t.Fatalf("SetStatus failed: %v", err)
	}
	got, err := client.GetSession(ctx, ref)
	if err != nil || got.Status != StatusWaiting {
		t.Fatalf("expected waiting status, got %+v (err=%v)", got, err)
	}

	// Exit the shell and verify WaitForStatus observes StatusExited (remain-on-exit keeps pane).
	if err := client.SendText(ctx, ref, "exit 0", true); err != nil {
		t.Fatalf("SendText exit failed: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	exitedSess, matched, err := client.WaitForStatus(waitCtx, ref, []Status{StatusExited}, 150*time.Millisecond)
	if err != nil || !matched || !exitedSess.Dead {
		t.Fatalf("expected exited dead session, matched=%v sess=%+v err=%v", matched, exitedSess, err)
	}

	// Restart dead pane and verify it comes back alive.
	if err := client.RestartSession(ctx, ref); err != nil {
		t.Fatalf("RestartSession failed: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	restarted, err := client.GetSession(ctx, ref)
	if err != nil || restarted.Dead {
		t.Fatalf("expected live session after restart, got %+v (err=%v)", restarted, err)
	}

	// Verify native tmux windows & panes tree (new-window, split-window, kill-window).
	if err := client.NewWindow(ctx, ref, "logs", "", []string{"/bin/sh"}); err != nil {
		t.Fatalf("NewWindow failed: %v", err)
	}
	if err := client.SplitPane(ctx, ref, true, "", []string{"/bin/sh"}); err != nil {
		t.Fatalf("SplitPane failed: %v", err)
	}
	withTree, err := client.GetSession(ctx, ref)
	if err != nil {
		t.Fatalf("GetSession with windows failed: %v", err)
	}
	if len(withTree.Windows) != 2 {
		t.Fatalf("expected 2 windows, got %d (%+v)", len(withTree.Windows), withTree.Windows)
	}
	if len(withTree.Windows[1].Panes) != 2 {
		t.Fatalf("expected 2 panes in second window, got %d", len(withTree.Windows[1].Panes))
	}
	if err := client.SelectWindow(ctx, ref, withTree.Windows[0].Index); err != nil {
		t.Fatalf("SelectWindow failed: %v", err)
	}
	if err := client.KillWindow(ctx, ref, withTree.Windows[1].Index); err != nil {
		t.Fatalf("KillWindow failed: %v", err)
	}

	// Rename session and verify new ID works.
	renamed, err := client.RenameSession(ctx, ref, "demo renamed")
	if err != nil || renamed.ID != "demo-renamed" {
		t.Fatalf("RenameSession failed: renamed=%+v err=%v", renamed, err)
	}
	ref = ParseRef(renamed.ID)

	// Kill session.
	if err := client.KillSession(ctx, ref); err != nil {
		t.Fatalf("KillSession failed: %v", err)
	}
	after, err := client.ListSessions(ctx, "local", false)
	if err != nil || len(after) != 0 {
		t.Fatalf("expected 0 sessions after kill, got %d (err=%v)", len(after), err)
	}
}
