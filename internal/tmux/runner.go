package tmux

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/queelius/ntmux/internal/config"
)

// Runner executes tmux commands on a target host (local or remote over SSH).
type Runner interface {
	Run(ctx context.Context, host string, stdin io.Reader, tmuxArgs ...string) (stdout string, stderr string, err error)
	AttachCommand(host, sessionName string, switchIfInside bool) (*exec.Cmd, bool)
	ShellCommand(host string, args ...string) string
}

// ExecRunner is the real OS-backed Runner using local tmux and OpenSSH (with ControlMaster).
type ExecRunner struct {
	Cfg     *config.Config
	Verbose bool
	LogOut  io.Writer
}

func NewExecRunner(cfg *config.Config, verbose bool) *ExecRunner {
	return &ExecRunner{
		Cfg:     cfg,
		Verbose: verbose,
		LogOut:  os.Stderr,
	}
}

func (r *ExecRunner) socketFor(host string) string {
	if isLocal(host) {
		return r.Cfg.Socket
	}
	return r.Cfg.ResolveHost(host).Socket
}

func (r *ExecRunner) controlPath() string {
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("ntmux-ssh-%d", os.Getuid()))
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, "cm-%C")
}

func isDefaultSocket(sock string) bool {
	return sock == "" || sock == "default"
}

func tmuxPrefixArgs(sock string, tmuxArgs ...string) []string {
	if isDefaultSocket(sock) {
		return append([]string{}, tmuxArgs...)
	}
	return append([]string{"-L", sock}, tmuxArgs...)
}

func (r *ExecRunner) buildExec(ctx context.Context, host string, tmuxArgs ...string) *exec.Cmd {
	sock := r.socketFor(host)
	fullTmux := tmuxPrefixArgs(sock, tmuxArgs...)
	if isLocal(host) {
		return exec.CommandContext(ctx, "tmux", fullTmux...)
	}

	hc := r.Cfg.ResolveHost(host)
	remoteCmd := "tmux " + joinShellQuoted(fullTmux)
	sshArgs := []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + r.controlPath(),
		"-o", "ControlPersist=300",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=5",
	}
	sshArgs = append(sshArgs, hc.SSHArgs...)
	sshArgs = append(sshArgs, "--", hc.SSHTarget, remoteCmd)
	return exec.CommandContext(ctx, "ssh", sshArgs...)
}

// Run executes a tmux command on local or remote host.
func (r *ExecRunner) Run(ctx context.Context, host string, stdin io.Reader, tmuxArgs ...string) (string, string, error) {
	cmd := r.buildExec(ctx, host, tmuxArgs...)
	if r.Verbose && r.LogOut != nil {
		fmt.Fprintf(r.LogOut, "+ %s\n", joinShellQuoted(cmd.Args))
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if stdin != nil {
		cmd.Stdin = stdin
	}
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// AttachCommand builds the command to interactively attach (or switch-client if already inside cac tmux).
// The returned bool is true if it is a non-TTY switch-client command rather than an interactive attach.
func (r *ExecRunner) AttachCommand(host, sessionName string, switchIfInside bool) (*exec.Cmd, bool) {
	sock := r.socketFor(host)
	if isLocal(host) {
		if switchIfInside && InsideSocket(sock) {
			return exec.Command("tmux", tmuxPrefixArgs(sock, "switch-client", "-t", sessionName)...), true
		}
		return exec.Command("tmux", tmuxPrefixArgs(sock, "attach-session", "-t", sessionName)...), false
	}
	hc := r.Cfg.ResolveHost(host)
	remoteCmd := "tmux " + joinShellQuoted(tmuxPrefixArgs(sock, "attach-session", "-t", sessionName))
	sshArgs := []string{
		"-t",
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + r.controlPath(),
		"-o", "ControlPersist=300",
	}
	sshArgs = append(sshArgs, hc.SSHArgs...)
	sshArgs = append(sshArgs, "--", hc.SSHTarget, remoteCmd)
	return exec.Command("ssh", sshArgs...), false
}

// ShellCommand returns a human-readable equivalent shell command (useful for teaching & debugging).
func (r *ExecRunner) ShellCommand(host string, tmuxArgs ...string) string {
	sock := r.socketFor(host)
	fullTmux := tmuxPrefixArgs(sock, tmuxArgs...)
	if isLocal(host) {
		return "tmux " + joinShellQuoted(fullTmux)
	}
	hc := r.Cfg.ResolveHost(host)
	remoteCmd := "tmux " + joinShellQuoted(fullTmux)
	return fmt.Sprintf("ssh -t %s %s", ShellQuote(hc.SSHTarget), ShellQuote(remoteCmd))
}

// InsideSocket returns true if the current process is already running inside the given tmux socket.
func InsideSocket(socket string) bool {
	tmuxEnv := os.Getenv("TMUX")
	if tmuxEnv == "" {
		return false
	}
	if socket == "" {
		socket = "default"
	}
	// TMUX env looks like "/tmp/tmux-1000/default,12345,0"
	parts := strings.SplitN(tmuxEnv, ",", 2)
	return filepath.Base(parts[0]) == socket
}

// ShellQuote safely single-quotes a string for POSIX shells.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '@' || r == '=') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func joinShellQuoted(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = ShellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func isLocal(host string) bool {
	return host == "" || host == "local"
}
