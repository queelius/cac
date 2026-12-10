package tmux

import (
	"bytes"
	"context"
	"fmt"
	"github.com/queelius/ntmux/internal/fsutil"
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

// controlPath returns the ssh ControlPath pattern, or "" when no private directory is available
// (connection sharing is then skipped). The directory holds ssh master sockets: if another local
// user could create files in it, they could plant a socket and have ntmux talk to their "host".
func (r *ExecRunner) controlPath() string {
	name := fmt.Sprintf("ntmux-ssh-%d", os.Getuid())
	bases := []string{os.Getenv("XDG_RUNTIME_DIR"), os.TempDir()}
	for _, base := range bases {
		if base == "" {
			continue
		}
		dir := filepath.Join(base, name)
		if err := fsutil.PrivateDir(dir); err != nil {
			if r.Verbose && r.LogOut != nil {
				fmt.Fprintf(r.LogOut, "ntmux: not using %s for ssh control sockets: %v\n", dir, err)
			}
			continue
		}
		return filepath.Join(dir, "cm-%C")
	}
	return ""
}

// controlArgs returns the ssh connection-sharing options, or nothing when no safe socket
// directory exists.
func (r *ExecRunner) controlArgs() []string {
	cp := r.controlPath()
	if cp == "" {
		return nil
	}
	return []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + cp,
		"-o", "ControlPersist=300",
	}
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

// ValidHost reports whether host is acceptable as an ssh destination: a host name, IP address
// or user@host made of ordinary characters, and never starting with "-" (which ssh would read
// as an option).
func ValidHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for i, r := range host {
		alnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if alnum || r == '_' {
			continue
		}
		if i > 0 && strings.ContainsRune(".-@:[]%", r) {
			continue
		}
		return false
	}
	return true
}

// checkHost refuses remote hosts that are malformed or, with strict_hosts, not configured.
func (r *ExecRunner) checkHost(host string) error {
	if isLocal(host) {
		return nil
	}
	if !ValidHost(host) {
		return fmt.Errorf("invalid host name %q", host)
	}
	if r.Cfg.StrictHosts {
		if _, ok := r.Cfg.Hosts[host]; !ok {
			return fmt.Errorf("host %q is not listed under [hosts] and strict_hosts is on", host)
		}
	}
	return nil
}

// escapeTmuxArgs keeps user-supplied text from ending a tmux command early. tmux treats an
// argument that ends in ";" as a command separator, so a list of keys could start a second
// command. A trailing ";" is written as "\;", which tmux reads literally.
func escapeTmuxArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if strings.HasSuffix(a, ";") {
			a = a[:len(a)-1] + `\;`
		}
		out[i] = a
	}
	return out
}

func (r *ExecRunner) buildExec(ctx context.Context, host string, tmuxArgs ...string) *exec.Cmd {
	sock := r.socketFor(host)
	fullTmux := tmuxPrefixArgs(sock, escapeTmuxArgs(tmuxArgs)...)
	if isLocal(host) {
		return exec.CommandContext(ctx, "tmux", fullTmux...)
	}

	hc := r.Cfg.ResolveHost(host)
	remoteCmd := "tmux " + joinShellQuoted(fullTmux)
	sshArgs := append(r.controlArgs(),
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=5",
	)
	sshArgs = append(sshArgs, hc.SSHArgs...)
	// "--" ends ssh's option parsing: whatever follows is the destination, never a flag.
	sshArgs = append(sshArgs, "--", hc.SSHTarget, remoteCmd)
	return exec.CommandContext(ctx, "ssh", sshArgs...)
}

// Run executes a tmux command on local or remote host.
func (r *ExecRunner) Run(ctx context.Context, host string, stdin io.Reader, tmuxArgs ...string) (string, string, error) {
	if err := r.checkHost(host); err != nil {
		return "", err.Error(), err
	}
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
	if err := r.checkHost(host); err != nil {
		// Never hand a malformed host to ssh; run a command that reports the problem instead.
		return exec.Command("sh", "-c", `echo "ntmux: $1" >&2; exit 1`, "sh", err.Error()), false
	}
	hc := r.Cfg.ResolveHost(host)
	remoteCmd := "tmux " + joinShellQuoted(tmuxPrefixArgs(sock, "attach-session", "-t", sessionName))
	sshArgs := append([]string{"-t"}, r.controlArgs()...)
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
