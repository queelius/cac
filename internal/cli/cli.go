package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/importer"
	"github.com/queelius/ntmux/internal/omni"
	"github.com/queelius/ntmux/internal/server"
	"github.com/queelius/ntmux/internal/themes"
	"github.com/queelius/ntmux/internal/tmux"
)

// App encapsulates CLI dependencies for clean testing.
type App struct {
	Cfg    *config.Config
	Client *tmux.Client
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
	IsTTY  func() bool
}

func defaultIsTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// Run parses global flags and dispatches the subcommand, returning a POSIX exit code.
func Run(args []string) int {
	var (
		cfgPath string
		socket  string
		verbose bool
	)

	// Extract leading global flags before the subcommand.
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "-v" || a == "--verbose" {
			verbose = true
			i++
		} else if (a == "-L" || a == "--socket") && i+1 < len(args) {
			socket = args[i+1]
			i += 2
		} else if strings.HasPrefix(a, "--socket=") {
			socket = strings.TrimPrefix(a, "--socket=")
			i++
		} else if a == "--config" && i+1 < len(args) {
			cfgPath = args[i+1]
			i += 2
		} else if strings.HasPrefix(a, "--config=") {
			cfgPath = strings.TrimPrefix(a, "--config=")
			i++
		} else {
			break
		}
	}
	rest := args[i:]

	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ntmux: %v\n", err)
		return 1
	}
	if socket != "" {
		cfg.Socket = socket
	}

	runner := tmux.NewExecRunner(cfg, verbose)
	client := tmux.NewClient(cfg, runner)
	app := &App{
		Cfg:    cfg,
		Client: client,
		In:     os.Stdin,
		Out:    os.Stdout,
		Err:    os.Stderr,
		IsTTY:  defaultIsTTY,
	}
	return app.Dispatch(context.Background(), rest)
}

func (a *App) Dispatch(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return a.cmdAttach(ctx, nil)
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "ls", "list", "ps":
		return a.cmdList(ctx, rest)
	case "new", "start", "run":
		return a.cmdNew(ctx, rest)
	case "attach", "a":
		return a.cmdAttach(ctx, rest)
	case "next":
		return a.cmdNext(ctx)
	case "peek", "screen", "cat":
		return a.cmdPeek(ctx, rest)
	case "log", "dump":
		return a.cmdLog(ctx, rest)
	case "send":
		return a.cmdSend(ctx, rest)
	case "keys", "key":
		return a.cmdKeys(ctx, rest)
	case "wait":
		return a.cmdWait(ctx, rest)
	case "status":
		return a.cmdStatus(ctx, rest)
	case "restart":
		return a.cmdRestart(ctx, rest)
	case "rename", "mv":
		return a.cmdRename(ctx, rest)
	case "pin":
		return a.cmdPin(ctx, rest, true)
	case "unpin":
		return a.cmdPin(ctx, rest, false)
	case "note":
		return a.cmdNote(ctx, rest)
	case "tag":
		return a.cmdTag(ctx, rest, false)
	case "untag":
		return a.cmdTag(ctx, rest, true)
	case "project":
		return a.cmdProject(ctx, rest)
	case "open":
		return a.cmdOpen(ctx, rest)
	case "themes":
		return a.cmdThemes(rest)
	case "omni":
		return a.cmdOmni(ctx, rest)
	case "dashboard", "dash":
		return a.cmdDashboard(ctx)
	case "pop":
		return a.cmdPop(ctx, rest)
	case "import":
		return a.cmdImport(ctx, rest)
	case "kill", "rm":
		return a.cmdKill(ctx, rest)
	case "serve", "web":
		return a.cmdServe(ctx, rest)
	case "config":
		return a.cmdConfig(rest)
	case "cheatsheet", "learn":
		fmt.Fprint(a.Out, cheatsheetText(a.Cfg.Socket))
		return 0
	case "version", "--version":
		fmt.Fprintf(a.Out, "ntmux %s — ntmux is Not tmux (actually, it is tmux) [socket: %s]\n", server.Version, a.Cfg.Socket)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(a.Out, usageText)
		return 0
	default:
		fmt.Fprintf(a.Err, "ntmux: unknown command %q (run 'ntmux help')\n", cmd)
		return 2
	}
}

func (a *App) cmdList(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	asJSON := fs.Bool("json", false, "output structured JSON")
	host := fs.String("host", "", "filter to a single host (local or SSH host)")
	tagFilter := fs.String("tag", "", "filter sessions carrying a specific tag")
	projFilter := fs.String("project", "", "filter sessions belonging to a project")
	noScreen := fs.Bool("no-screen", false, "skip pane capture (faster)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}

	var (
		sessions []tmux.Session
		hostErrs []tmux.HostError
		err      error
	)
	if *host != "" {
		sessions, err = a.Client.ListSessions(ctx, *host, !*noScreen)
		if err != nil {
			fmt.Fprintf(a.Err, "cac ls: %v\n", err)
			return 1
		}
	} else {
		sessions, hostErrs = a.Client.ListAllHosts(ctx, !*noScreen)
	}

	if *tagFilter != "" || *projFilter != "" {
		wantTag := strings.ToLower(strings.TrimSpace(*tagFilter))
		wantProj := strings.ToLower(strings.TrimSpace(*projFilter))
		filtered := make([]tmux.Session, 0, len(sessions))
		for _, s := range sessions {
			if wantProj != "" && strings.ToLower(s.Project) != wantProj {
				continue
			}
			if wantTag != "" {
				found := false
				for _, t := range s.Tags {
					if t == wantTag {
						found = true
						break
					}
				}
				if !found {
					continue
				}
			}
			filtered = append(filtered, s)
		}
		sessions = filtered
	}

	if *asJSON {
		if sessions == nil {
			sessions = []tmux.Session{}
		}
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(sessions)
		return 0
	}

	if len(sessions) == 0 {
		fmt.Fprintln(a.Out, "No active tmux sessions. Start one with: tmux new -s mytask  (or ntmux new)")
	} else {
		fmt.Fprintf(a.Out, "%-10s %-24s %-10s %-22s %-6s %s\n", "STATUS", "SESSION", "AGENT", "DIR / BRANCH", "IDLE", "TAIL")
		for _, s := range sessions {
			loc := filepath.Base(s.Cwd)
			if s.GitBranch != "" {
				loc += " (" + s.GitBranch + ")"
			}
			tail := ""
			if len(s.Tail) > 0 {
				tail = truncate(s.Tail[len(s.Tail)-1], 52)
			}
			label := s.ID
			if len(s.Windows) > 1 {
				label += fmt.Sprintf(" [%dw]", len(s.Windows))
			}
			if s.Pinned {
				label = "★ " + label
			}
			fmt.Fprintf(a.Out, "%-10s %-24s %-10s %-22s %-6s %s\n",
				formatStatusIcon(s.Status),
				truncate(label, 24),
				truncate(s.Agent, 10),
				truncate(loc, 22),
				formatAge(s.IdleSeconds),
				tail,
			)
		}
	}
	for _, he := range hostErrs {
		fmt.Fprintf(a.Err, "warning: host %s unreachable: %s\n", he.Host, he.Error)
	}
	return 0
}

func (a *App) cmdNew(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	name := fs.String("name", "", "session name (auto-generated if omitted)")
	nameShort := fs.String("n", "", "shorthand for --name")
	host := fs.String("host", "local", "target host (local, configured host, or SSH target)")
	sshWrap := fs.String("ssh", "", "create a local session wrapping ssh -t <target>")
	dir := fs.String("dir", "", "working directory")
	note := fs.String("note", "", "optional note")
	detach := fs.Bool("d", false, "stay detached (do not attach immediately)")
	detachLong := fs.Bool("detach", false, "stay detached (do not attach immediately)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}

	pos := fs.Args()
	var (
		presetName string
		customCmd  []string
		cwd        = *dir
	)

	// Split positional args on "--" if present (flag.FlagSet consumes the first "--" already).
	// Check raw args for explicit "--" to distinguish preset vs custom command.
	explicitDashDash := false
	for _, raw := range args {
		if raw == "--" {
			explicitDashDash = true
			break
		}
	}

	if explicitDashDash && len(pos) > 0 {
		customCmd = pos
		presetName = filepath.Base(pos[0])
	} else if len(pos) > 0 {
		if _, ok := a.Cfg.Presets[pos[0]]; ok {
			presetName = pos[0]
			if len(pos) > 1 && cwd == "" {
				cwd = pos[1]
			}
		} else {
			// Treat positional args as a direct command (e.g. `cac new python3 -i`).
			customCmd = pos
			presetName = filepath.Base(pos[0])
		}
	} else {
		presetName = "shell"
	}

	finalName := *name
	if finalName == "" {
		finalName = *nameShort
	}

	opts := tmux.NewOptions{
		Name:  finalName,
		Host:  *host,
		Agent: presetName,
		Cwd:   cwd,
		Cmd:   customCmd,
		Note:  *note,
	}

	if p, ok := a.Cfg.Presets[presetName]; ok && len(opts.Cmd) == 0 {
		opts.Cmd = p.Cmd
		opts.Env = p.Env
	}

	if *sshWrap != "" {
		opts.Host = "local"
		remoteSession := opts.Name
		if remoteSession == "" {
			remoteSession = tmux.SanitizeName(*sshWrap + "-" + presetName)
		}
		remoteTmux := fmt.Sprintf("tmux -L %s new-session -As %s", tmux.ShellQuote(a.Cfg.Socket), tmux.ShellQuote(remoteSession))
		if len(opts.Cmd) > 0 {
			remoteTmux += " " + tmux.ShellQuote(strings.Join(opts.Cmd, " "))
		}
		opts.Cmd = []string{"ssh", "-t", *sshWrap, remoteTmux}
		if opts.Name == "" {
			opts.Name = remoteSession
		}
		opts.Agent = "ssh:" + *sshWrap
	}

	sess, err := a.Client.NewSession(ctx, opts)
	if err != nil {
		fmt.Fprintf(a.Err, "cac new: %v\n", err)
		return 1
	}

	stayDetached := *detach || *detachLong || !a.IsTTY()
	if stayDetached {
		fmt.Fprintln(a.Out, sess.ID)
		return 0
	}

	return a.attachRef(tmux.ParseRef(sess.ID))
}

func (a *App) cmdAttach(ctx context.Context, args []string) int {
	if len(args) > 0 {
		return a.attachRef(tmux.ParseRef(args[0]))
	}

	// Inside cac tmux already? Pop open tmux's native live-preview session tree!
	if tmux.InsideSocket(a.Cfg.Socket) && a.IsTTY() {
		var tArgs []string
		if a.Cfg.Socket != "" && a.Cfg.Socket != "default" {
			tArgs = append(tArgs, "-L", a.Cfg.Socket)
		}
		tArgs = append(tArgs, "choose-tree", "-Z", "-s")
		cmd := exec.Command("tmux", tArgs...)
		cmd.Stdin = a.In
		cmd.Stdout = a.Out
		cmd.Stderr = a.Err
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(a.Err, "cac attach: %v\n", err)
			return 1
		}
		return 0
	}

	sessions, hostErrs := a.Client.ListAllHosts(ctx, true)
	for _, he := range hostErrs {
		fmt.Fprintf(a.Err, "warning: host %s unreachable: %s\n", he.Host, he.Error)
	}
	if len(sessions) == 0 {
		fmt.Fprintln(a.Out, "No active cac sessions.")
		fmt.Fprintln(a.Out, "Start one with:")
		fmt.Fprintln(a.Out, "  cac new claude [dir]")
		fmt.Fprintln(a.Out, "  cac new codex  [dir]")
		fmt.Fprintln(a.Out, "  cac new agy    [dir]")
		fmt.Fprintln(a.Out, "  cac serve             # launch web UI + HTTP API")
		return 0
	}
	if !a.IsTTY() {
		for _, s := range sessions {
			fmt.Fprintln(a.Out, s.ID)
		}
		return 0
	}

	fmt.Fprintln(a.Out, "Active cac sessions:")
	for i, s := range sessions {
		tail := ""
		if len(s.Tail) > 0 {
			tail = " | " + truncate(s.Tail[len(s.Tail)-1], 45)
		}
		fmt.Fprintf(a.Out, "  [%d] %-9s %-22s (%s) %s%s\n",
			i+1, formatStatusIcon(s.Status), s.ID, s.Agent, filepath.Base(s.Cwd), tail)
	}
	fmt.Fprint(a.Out, "Select number or session id (q to quit): ")

	reader := bufio.NewReader(a.In)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return 0
	}
	choice := strings.TrimSpace(line)
	if choice == "" || choice == "q" || choice == "quit" {
		return 0
	}
	if idx, err := strconv.Atoi(choice); err == nil && idx >= 1 && idx <= len(sessions) {
		return a.attachRef(tmux.ParseRef(sessions[idx-1].ID))
	}
	return a.attachRef(tmux.ParseRef(choice))
}

func (a *App) cmdNext(ctx context.Context) int {
	sessions, _ := a.Client.ListAllHosts(ctx, true)
	if len(sessions) == 0 {
		fmt.Fprintln(a.Err, "cac next: no active sessions")
		return 1
	}
	// ListAllHosts already sorts waiting -> working -> idle -> exited.
	target := sessions[0]
	for _, s := range sessions {
		if s.Status == tmux.StatusWaiting {
			target = s
			break
		}
	}
	if !a.IsTTY() {
		fmt.Fprintln(a.Out, target.ID)
		return 0
	}
	return a.attachRef(tmux.ParseRef(target.ID))
}

func (a *App) attachRef(ref tmux.SessionRef) int {
	ref = ref.Normalized()
	cmd, isSwitch := a.Client.Runner.AttachCommand(ref.Host, ref.Name, true)
	if !isSwitch {
		cmd.Stdin = a.In
		cmd.Stdout = a.Out
		cmd.Stderr = a.Err
	}
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(a.Err, "cac attach %s: %v\n", ref.String(), err)
		return 1
	}
	return 0
}

func (a *App) cmdPeek(ctx context.Context, args []string) int {
	return a.captureCmd("peek", 60, ctx, args)
}

func (a *App) cmdLog(ctx context.Context, args []string) int {
	return a.captureCmd("log", 5000, ctx, args)
}

func (a *App) captureCmd(name string, defaultLines int, ctx context.Context, args []string) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.Err)
	lines := fs.Int("n", defaultLines, "number of scrollback lines")
	ansi := fs.Bool("ansi", false, "preserve ANSI color escape codes")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintf(a.Err, "usage: cac %s [-n %d] [--ansi] <session>\n", name, defaultLines)
		return 2
	}
	ref := tmux.ParseRef(fs.Arg(0))
	out, err := a.Client.CapturePane(ctx, ref, *lines, *ansi)
	if err != nil {
		fmt.Fprintf(a.Err, "cac %s: %v\n", name, err)
		return 1
	}
	fmt.Fprint(a.Out, out)
	return 0
}

func (a *App) cmdSend(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	noEnter := fs.Bool("no-enter", false, "do not press Enter after pasting text")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(a.Err, "usage: cac send [--no-enter] <session> [text...]   (or pipe stdin)")
		return 2
	}
	ref := tmux.ParseRef(fs.Arg(0))
	var text string
	if fs.NArg() > 1 {
		text = strings.Join(fs.Args()[1:], " ")
	} else {
		data, err := io.ReadAll(a.In)
		if err != nil {
			fmt.Fprintf(a.Err, "cac send: read stdin: %v\n", err)
			return 1
		}
		text = strings.TrimRight(string(data), "\r\n")
	}

	if err := a.Client.SendText(ctx, ref, text, !*noEnter); err != nil {
		fmt.Fprintf(a.Err, "cac send: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) cmdKeys(ctx context.Context, args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(a.Err, "usage: cac keys <session> <key...>   (e.g. cac keys foo C-c)")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	if err := a.Client.SendKeys(ctx, ref, args[1:]...); err != nil {
		fmt.Fprintf(a.Err, "cac keys: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) cmdWait(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	forStates := fs.String("for", "idle,waiting,exited", "comma-separated target statuses")
	timeoutSec := fs.Int("timeout", 120, "timeout in seconds")
	peek := fs.Bool("peek", false, "print recent screen lines when done")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(a.Err, "usage: cac wait [--for idle,waiting,exited] [--timeout 120] [--peek] <session>")
		return 2
	}
	ref := tmux.ParseRef(fs.Arg(0))

	var targets []tmux.Status
	for _, part := range strings.Split(*forStates, ",") {
		if st, ok := tmux.ParseStatus(part); ok {
			targets = append(targets, st)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(*timeoutSec)*time.Second)
	defer cancel()

	sess, matched, err := a.Client.WaitForStatus(waitCtx, ref, targets, 750*time.Millisecond)
	if err != nil {
		fmt.Fprintf(a.Err, "cac wait: %v\n", err)
		return 1
	}

	if *asJSON {
		out := map[string]any{"matched": matched, "session": sess}
		if *peek {
			if txt, err := a.Client.CapturePane(ctx, ref, 60, false); err == nil {
				out["screen"] = txt
			}
		}
		_ = json.NewEncoder(a.Out).Encode(out)
	} else {
		if sess != nil {
			fmt.Fprintf(a.Out, "%s: %s (matched=%v)\n", sess.ID, sess.Status, matched)
		}
		if *peek {
			if txt, err := a.Client.CapturePane(ctx, ref, 60, false); err == nil {
				fmt.Fprint(a.Out, txt)
			}
		}
	}

	if !matched {
		return 124
	}
	return 0
}

func (a *App) cmdStatus(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(a.Err, "usage: cac status <working|waiting|idle> [session]")
		return 2
	}
	st, ok := tmux.ParseStatus(args[0])
	if !ok {
		fmt.Fprintf(a.Err, "cac status: invalid status %q (expected working, waiting, or idle)\n", args[0])
		return 2
	}

	var ref tmux.SessionRef
	if len(args) >= 2 {
		ref = tmux.ParseRef(args[1])
	} else if envSess := os.Getenv("NTMUX_SESSION"); envSess != "" {
		ref = tmux.ParseRef(envSess)
	} else if envSess := os.Getenv("CAC_SESSION"); envSess != "" {
		ref = tmux.ParseRef(envSess)
	} else if tmux.InsideSocket(a.Cfg.Socket) {
		out, _, err := a.Client.Runner.Run(ctx, "local", nil, "display-message", "-p", "#{session_name}")
		if err != nil || strings.TrimSpace(out) == "" {
			fmt.Fprintln(a.Err, "cac status: could not detect current session; pass session id explicitly")
			return 1
		}
		ref = tmux.SessionRef{Name: strings.TrimSpace(out), Host: "local"}
	} else {
		fmt.Fprintln(a.Err, "cac status: not inside a cac session; pass session id explicitly")
		return 2
	}

	if err := a.Client.SetStatus(ctx, ref, st); err != nil {
		fmt.Fprintf(a.Err, "cac status: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) cmdRestart(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(a.Err, "usage: cac restart <session>")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	if err := a.Client.RestartSession(ctx, ref); err != nil {
		fmt.Fprintf(a.Err, "cac restart: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) cmdRename(ctx context.Context, args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(a.Err, "usage: cac rename <session> <new-name>")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	sess, err := a.Client.RenameSession(ctx, ref, args[1])
	if err != nil {
		fmt.Fprintf(a.Err, "cac rename: %v\n", err)
		return 1
	}
	fmt.Fprintln(a.Out, sess.ID)
	return 0
}

func (a *App) cmdPin(ctx context.Context, args []string, pinned bool) int {
	if len(args) < 1 {
		if pinned {
			fmt.Fprintln(a.Err, "usage: cac pin <session...>")
		} else {
			fmt.Fprintln(a.Err, "usage: cac unpin <session...>")
		}
		return 2
	}
	rc := 0
	for _, id := range args {
		if err := a.Client.SetPinned(ctx, tmux.ParseRef(id), pinned); err != nil {
			fmt.Fprintf(a.Err, "cac pin %s: %v\n", id, err)
			rc = 1
		}
	}
	return rc
}

func (a *App) cmdNote(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(a.Err, "usage: cac note <session> [note text...]   (omit text to clear)")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	note := strings.Join(args[1:], " ")
	if err := a.Client.SetNote(ctx, ref, note); err != nil {
		fmt.Fprintf(a.Err, "cac note: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) cmdTag(ctx context.Context, args []string, remove bool) int {
	if len(args) < 2 {
		if remove {
			fmt.Fprintln(a.Err, "usage: cac untag <session> <tag...>")
		} else {
			fmt.Fprintln(a.Err, "usage: cac tag <session> <tag...>")
		}
		return 2
	}
	ref := tmux.ParseRef(args[0])
	var (
		tags []string
		err  error
	)
	if remove {
		tags, err = a.Client.RemoveTags(ctx, ref, args[1:])
	} else {
		tags, err = a.Client.AddTags(ctx, ref, args[1:])
	}
	if err != nil {
		fmt.Fprintf(a.Err, "cac tag: %v\n", err)
		return 1
	}
	fmt.Fprintf(a.Out, "%s: [%s]\n", ref.String(), strings.Join(tags, ", "))
	return 0
}

func (a *App) cmdProject(ctx context.Context, args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(a.Err, "usage: cac project <session> <project-name>")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	if err := a.Client.SetProject(ctx, ref, args[1]); err != nil {
		fmt.Fprintf(a.Err, "cac project: %v\n", err)
		return 1
	}
	fmt.Fprintf(a.Out, "%s -> project %s\n", ref.String(), args[1])
	return 0
}

func (a *App) cmdOpen(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(a.Err, "usage: cac open <session>   (prints or opens detected remote-control URL)")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	sess, err := a.Client.GetSession(ctx, ref)
	if err != nil {
		fmt.Fprintf(a.Err, "cac open: %v\n", err)
		return 1
	}
	if sess.RemoteURL == "" {
		fmt.Fprintf(a.Err, "cac open: no remote control URL detected on %s\n", ref.String())
		return 1
	}
	fmt.Fprintln(a.Out, sess.RemoteURL)
	if a.IsTTY() {
		if opener, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command(opener, sess.RemoteURL).Start()
		}
	}
	return 0
}

func (a *App) cmdThemes(args []string) int {
	dir, _ := themes.EnsureDir("")
	list := themes.LoadAll(dir)
	fmt.Fprintf(a.Out, "Themes directory: %s (drop *.json files here)\n", dir)
	for _, t := range list {
		fmt.Fprintf(a.Out, "  %-20s %s\n", t.ID, t.Name)
	}
	return 0
}

func (a *App) cmdOmni(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("omni", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	detach := fs.Bool("d", false, "stay detached")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}
	agent := "agy"
	if fs.NArg() > 0 {
		agent = fs.Arg(0)
	}
	apiBase := "http://" + a.Cfg.Listen
	dir, err := omni.EnsureWorkspace("", apiBase)
	if err != nil {
		fmt.Fprintf(a.Err, "cac omni: %v\n", err)
		return 1
	}

	if existing, err := a.Client.GetSession(ctx, tmux.ParseRef("omni")); err == nil {
		if *detach || !a.IsTTY() {
			fmt.Fprintln(a.Out, existing.ID)
			return 0
		}
		return a.attachRef(tmux.ParseRef(existing.ID))
	}

	var cmd []string
	if p, ok := a.Cfg.Presets[agent]; ok {
		cmd = p.Cmd
	} else if agent != "shell" {
		cmd = []string{agent}
	}
	sess, err := a.Client.NewSession(ctx, tmux.NewOptions{
		Name:  "omni",
		Host:  "local",
		Agent: agent,
		Cwd:   dir,
		Cmd:   cmd,
		Note:  "Fleet commander (INSTRUCTIONS.md)",
	})
	if err != nil {
		fmt.Fprintf(a.Err, "cac omni: %v\n", err)
		return 1
	}
	_ = a.Client.SetPinned(ctx, tmux.ParseRef(sess.ID), true)
	_, _ = a.Client.AddTags(ctx, tmux.ParseRef(sess.ID), []string{"omni"})
	if *detach || !a.IsTTY() {
		fmt.Fprintln(a.Out, sess.ID)
		return 0
	}
	return a.attachRef(tmux.ParseRef(sess.ID))
}

func (a *App) cmdDashboard(ctx context.Context) int {
	sessions, hostErrs := a.Client.ListAllHosts(ctx, true)
	byStatus := map[tmux.Status]int{}
	byAgent := map[string]int{}
	byProject := map[string]int{}
	var remoteURLs []string
	for _, s := range sessions {
		byStatus[s.Status]++
		byAgent[s.Agent]++
		if s.Project != "" {
			byProject[s.Project]++
		}
		if s.RemoteURL != "" {
			remoteURLs = append(remoteURLs, fmt.Sprintf("  %s -> %s", s.ID, s.RemoteURL))
		}
	}
	fmt.Fprintf(a.Out, "=== cac Fleet Telemetry (%d sessions) ===\n", len(sessions))
	fmt.Fprintf(a.Out, "Status:  waiting=%d  working=%d  idle=%d  exited=%d\n",
		byStatus[tmux.StatusWaiting], byStatus[tmux.StatusWorking], byStatus[tmux.StatusIdle], byStatus[tmux.StatusExited])
	fmt.Fprint(a.Out, "Agents: ")
	for k, v := range byAgent {
		fmt.Fprintf(a.Out, " %s=%d", k, v)
	}
	fmt.Fprintln(a.Out)
	fmt.Fprintf(a.Out, "Projects: %d distinct\n", len(byProject))
	if len(remoteURLs) > 0 {
		fmt.Fprintln(a.Out, "Remote Control URLs:")
		for _, u := range remoteURLs {
			fmt.Fprintln(a.Out, u)
		}
	}
	for _, he := range hostErrs {
		fmt.Fprintf(a.Err, "warning: host %s unreachable: %s\n", he.Host, he.Error)
	}
	return 0
}

func (a *App) cmdPop(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(a.Err, "usage: cac pop <session>   (opens session in a new Ghostty window)")
		return 2
	}
	ref := tmux.ParseRef(args[0])
	if _, err := a.Client.GetSession(ctx, ref); err != nil {
		fmt.Fprintf(a.Err, "cac pop: %v\n", err)
		return 1
	}
	selfBin, err := os.Executable()
	if err != nil {
		selfBin = "cac"
	}

	termBin := "ghostty"
	if _, err := exec.LookPath("ghostty"); err != nil {
		if envTerm := os.Getenv("TERMINAL"); envTerm != "" {
			termBin = envTerm
		} else {
			fmt.Fprintln(a.Err, "cac pop: ghostty not found in PATH (set $TERMINAL or run 'cac attach' in a new terminal)")
			return 1
		}
	}

	cmd := exec.Command(termBin, "-e", selfBin, "-L", a.Cfg.Socket, "attach", ref.String())
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(a.Err, "cac pop: launch %s: %v\n", termBin, err)
		return 1
	}
	fmt.Fprintf(a.Out, "popped %s in %s (pid %d)\n", ref.String(), termBin, cmd.Process.Pid)
	return 0
}

func (a *App) cmdImport(ctx context.Context, args []string) int {
	// Accept optional source name "ghostty" (default)
	if len(args) > 0 && args[0] == "ghostty" {
		args = args[1:]
	}

	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	apply := fs.Bool("apply", false, "actually create cac sessions (default is safe dry-run preview)")
	stopOld := fs.Bool("stop-old", false, "gracefully SIGTERM the old Ghostty agent before resuming in cac")
	closeOld := fs.Bool("close-old", false, "also SIGHUP old Ghostty shells after migrating")
	includeActive := fs.Bool("include-active", false, "also import active/busy tabs (default bypasses active tabs)")
	only := fs.String("only", "", "comma-separated filter matching session name, agent, or dir substring")
	asJSON := fs.Bool("json", false, "output discovered tabs as JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}

	tabs, err := importer.DiscoverGhosttyTabs()
	if err != nil {
		fmt.Fprintf(a.Err, "cac import: %v\n", err)
		return 1
	}

	var filters []string
	if strings.TrimSpace(*only) != "" {
		for _, p := range strings.Split(*only, ",") {
			if s := strings.TrimSpace(strings.ToLower(p)); s != "" {
				filters = append(filters, s)
			}
		}
	}

	filtered := make([]importer.Tab, 0, len(tabs))
	for _, t := range tabs {
		if len(filters) > 0 {
			hay := strings.ToLower(t.SuggestedName + " " + t.ChildComm + " " + t.Cwd)
			matched := false
			for _, f := range filters {
				if strings.Contains(hay, f) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		filtered = append(filtered, t)
	}

	if *asJSON {
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(filtered)
		return 0
	}

	if len(filtered) == 0 {
		fmt.Fprintln(a.Out, "No matching Ghostty tabs found.")
		return 0
	}

	if !*apply {
		idleCount, activeCount := 0, 0
		for _, t := range filtered {
			if t.Active {
				activeCount++
			} else {
				idleCount++
			}
		}
		fmt.Fprintf(a.Out, "Discovered %d Ghostty tab(s): %d idle (ready to import), %d active (bypassed by default)\n\n",
			len(filtered), idleCount, activeCount)
		fmt.Fprintf(a.Out, "%-26s %-7s %-8s %-20s %s\n", "PROPOSED SESSION", "TTY", "CURRENT", "STATE", "RESUME COMMAND")
		for _, t := range filtered {
			cur := t.ChildComm
			if cur == "" {
				cur = "(shell)"
			}
			stateStr := fmt.Sprintf("idle (%s)", formatAge(t.TTYIdleSec))
			if t.Active {
				stateStr = "SKIP: " + t.ActiveReason
			}
			resumeStr := "(plain shell)"
			if len(t.ResumeCmd) > 0 {
				resumeStr = strings.Join(t.ResumeCmd, " ")
			}
			fmt.Fprintf(a.Out, "%-26s %-7s %-8s %-20s %s\n",
				truncate(t.SuggestedName, 26), t.TTY, truncate(cur, 8), truncate(stateStr, 20), truncate(resumeStr, 48))
		}
		fmt.Fprintln(a.Out, "\nTo import all idle tabs (active tabs are automatically bypassed):")
		fmt.Fprintln(a.Out, "  cac import ghostty --apply --stop-old")
		return 0
	}

	existingList, _ := a.Client.ListSessions(ctx, "local", false)
	existing := make(map[string]bool, len(existingList))
	for _, s := range existingList {
		existing[s.Name] = true
	}

	created := 0
	skipped := 0
	for _, t := range filtered {
		if t.IsSelf {
			fmt.Fprintf(a.Out, "skip  %-26s (self)\n", t.SuggestedName)
			skipped++
			continue
		}
		if t.Active && !*includeActive {
			fmt.Fprintf(a.Out, "skip  %-26s (%s)\n", t.SuggestedName, t.ActiveReason)
			skipped++
			continue
		}
		if existing[t.SuggestedName] {
			fmt.Fprintf(a.Out, "skip  %-26s (already exists in cac)\n", t.SuggestedName)
			skipped++
			continue
		}

		if *stopOld && t.ChildPID > 0 && t.ChildComm != "ssh" {
			if err := importer.StopProcess(t.ChildPID); err != nil {
				fmt.Fprintf(a.Err, "warn  %-26s stop pid %d: %v\n", t.SuggestedName, t.ChildPID, err)
			} else {
				time.Sleep(450 * time.Millisecond)
			}
		}

		sess, err := a.Client.NewSession(ctx, tmux.NewOptions{
			Name: t.SuggestedName,
			Host: "local",
			Cwd:  t.Cwd,
			Note: "imported from ghostty " + t.TTY,
		})
		if err != nil {
			fmt.Fprintf(a.Err, "fail  %-26s: %v\n", t.SuggestedName, err)
			continue
		}
		existing[sess.Name] = true
		if len(t.ResumeCmd) > 0 {
			quoted := make([]string, len(t.ResumeCmd))
			for i, arg := range t.ResumeCmd {
				quoted[i] = tmux.ShellQuote(arg)
			}
			time.Sleep(150 * time.Millisecond)
			_ = a.Client.SendText(ctx, tmux.ParseRef(sess.ID), strings.Join(quoted, " "), true)
		}
		if *closeOld && t.ShellPID > 0 {
			_ = importer.CloseShell(t.ShellPID)
		}
		fmt.Fprintf(a.Out, "ok    %-26s -> %s\n", sess.ID, t.Cwd)
		created++
	}
	fmt.Fprintf(a.Out, "\nImported %d idle session(s), bypassed %d active/existing. View with 'cac ls' or http://127.0.0.1:7682/\n", created, skipped)
	return 0
}

func (a *App) cmdKill(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(a.Err, "usage: cac kill <session...>")
		return 2
	}
	rc := 0
	for _, id := range args {
		if err := a.Client.KillSession(ctx, tmux.ParseRef(id)); err != nil {
			fmt.Fprintf(a.Err, "cac kill %s: %v\n", id, err)
			rc = 1
		}
	}
	return rc
}

func (a *App) cmdServe(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	listen := fs.String("listen", a.Cfg.Listen, "address to bind (e.g. 127.0.0.1:7681 or 0.0.0.0:7681)")
	token := fs.String("token", a.Cfg.Token, "optional bearer token for API & Web UI auth")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return 2
	}

	a.Cfg.Listen = *listen
	a.Cfg.Token = *token
	_, _ = a.Client.EnsureTmuxConf()

	srv := server.New(a.Cfg, a.Client)
	httpSrv := &http.Server{
		Addr:              a.Cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-sigCtx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	url := "http://" + a.Cfg.Listen
	if strings.HasPrefix(a.Cfg.Listen, ":") {
		url = "http://127.0.0.1" + a.Cfg.Listen
	}
	fmt.Fprintf(a.Out, "ntmux web & API listening on %s\n", url)
	fmt.Fprintf(a.Out, "  Web UI:     %s/\n", url)
	fmt.Fprintf(a.Out, "  LLM guide:  %s/llms.txt\n", url)
	if a.Cfg.Socket == "" || a.Cfg.Socket == "default" {
		fmt.Fprintln(a.Out, "  tmux:       default server (plain `tmux ls`)")
	} else {
		fmt.Fprintf(a.Out, "  tmux:       tmux -L %s\n", a.Cfg.Socket)
	}
	if a.Cfg.Token != "" {
		fmt.Fprintln(a.Out, "  Auth:       Bearer token enabled")
	}

	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(a.Err, "cac serve: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) cmdConfig(args []string) int {
	sub := "path"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "path":
		fmt.Fprintf(a.Out, "config:    %s\n", config.DefaultConfigPath())
		fmt.Fprintf(a.Out, "tmux.conf: %s\n", a.Cfg.TmuxConf)
		fmt.Fprintf(a.Out, "socket:    %s\n", a.Cfg.Socket)
		return 0
	case "init":
		cfgPath := config.DefaultConfigPath()
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			fmt.Fprintf(a.Err, "cac config init: %v\n", err)
			return 1
		}
		if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(cfgPath, []byte(config.SampleTOML()), 0o644); err != nil {
				fmt.Fprintf(a.Err, "cac config init: %v\n", err)
				return 1
			}
			fmt.Fprintf(a.Out, "wrote %s\n", cfgPath)
		} else {
			fmt.Fprintf(a.Out, "exists %s (left untouched)\n", cfgPath)
		}
		tmuxPath, err := a.Client.EnsureTmuxConf()
		if err != nil {
			fmt.Fprintf(a.Err, "cac config init tmux.conf: %v\n", err)
			return 1
		}
		fmt.Fprintf(a.Out, "tmux.conf ready at %s\n", tmuxPath)
		return 0
	case "tmux":
		fmt.Fprint(a.Out, tmux.DefaultTmuxConf)
		return 0
	default:
		fmt.Fprintln(a.Err, "usage: cac config [path|init|tmux]")
		return 2
	}
}

func formatStatusIcon(s tmux.Status) string {
	switch s {
	case tmux.StatusWaiting:
		return "▲ waiting"
	case tmux.StatusWorking:
		return "● working"
	case tmux.StatusIdle:
		return "✓ idle"
	case tmux.StatusExited:
		return "✗ exited"
	default:
		return string(s)
	}
}

func formatAge(sec int64) string {
	if sec < 5 {
		return "now"
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// parseFlagsFlexible allows flags to appear after positional arguments (stopping at "--"),
// avoiding Go flag.FlagSet's strict leading-flag-only behavior (e.g. `cac new claude -d`).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	var flags, pos []string
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && !boolFlags[name] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
		} else {
			pos = append(pos, a)
		}
	}

	reordered := append(flags, "--")
	reordered = append(reordered, pos...)
	return fs.Parse(reordered)
}

const usageText = `ntmux — ntmux is Not tmux (actually, it is tmux)
Thin Web UI, SSH multi-host view, and HTTP/LLM API over native tmux.

Usage:
  ntmux [-v] [-L <socket>] [--config <path>] <command> [args...]

Primary usage:
  ntmux serve            Start Web UI + HTTP/LLM API + WebSocket PTY (default 127.0.0.1:7682)

Terminal / scripting helpers (plain tmux works seamlessly alongside these):
  (no args)              Interactive session picker (or tmux choose-tree inside tmux)
  ls [--json]            List local + SSH tmux sessions (--host, --tag, --project, --no-screen)
  new [preset] [dir]     Spawn session (default: shell; presets: claude, codex, agy, shell)
  attach [id]            Attach to session (local or name@host over SSH)
  pop <id>               Pop session out into its own new Ghostty window
  import [ghostty]       Discover & safely import idle Ghostty tabs (dry-run by default)
  rename <id> <new>      Rename a session
  pin / unpin <id...>    Pin or unpin sessions at the top of the list
  note <id> [text...]    Attach or clear a short note on a session
  tag / untag <id> <t..> Add or remove persistent multi-tags on a session
  project <id> <name>    Set persistent project label on a session
  open <id>              Print/open detected remote-control URL for a session
  themes                 List built-in & custom themes (~/.config/ntmux/themes)
  omni [agent]           Start/attach the Omni fleet-commander agent (CLAUDE/AGENTS/GEMINI.md)
  dashboard              Print fleet telemetry summary
  next                   Jump to next session needing attention
  peek <id> [-n 60]      Capture recent screen lines to stdout
  log <id> [-n 5000]     Dump full scrollback history to stdout
  send <id> [text...]    Paste text + Enter safely (reads stdin if no text args)
  keys <id> <key...>     Send raw tmux keys (e.g. C-c, Escape, Enter, y)
  wait <id>              Wait until status matches (--for idle,waiting,exited --timeout 120)
  status <state> [id]    Set explicit status hook (working|waiting|idle)
  restart <id>           Respawn pane with its original command
  kill <id...>           Kill one or more sessions
  config [path|init|tmux] Inspect or initialize config.toml and tmux.conf
  cheatsheet             Print practical tmux + ssh + ntmux guide
  version                Show version
`

func cheatsheetText(socket string) string {
	tmuxCmd := "tmux"
	if socket != "" && socket != "default" {
		tmuxCmd = "tmux -L " + socket
	}
	return fmt.Sprintf(`=== cac + tmux + ssh Quick Mastery Cheatsheet ===

Everything in cac is a plain tmux session (%s).
You can always use native tmux or ssh directly alongside cac!

1. Inside ANY cac session (default tmux prefix is Ctrl-b):
   Alt-g          Jump directly to live session switcher (with pane previews!)
   Ctrl-b s       Same live session switcher (arrow keys preview, Enter switches, x kills)
   Ctrl-b d       Detach (session keeps running in background!)
   Ctrl-b [       Scroll / copy mode (arrows/PgUp, Space to select, Enter to copy, q to exit)
   Ctrl-b R       Restart a dead/exited pane (remain-on-exit keeps crash logs visible)

2. Detach / attach across terminals & SSH:
   cac ls                                        # see all local + remote agents
   %s ls                                         # exact native tmux equivalent
   cac attach myrepo-claude                      # attach from any terminal
   %s attach -t myrepo-claude                    # exact native tmux equivalent
   ssh -t mybox '%s attach -t foo'               # attach directly over plain SSH
   cac attach foo@mybox                          # same thing via cac

3. Make SSH instant (~30ms) by adding ControlMaster to ~/.ssh/config:
   Host *
     ControlMaster auto
     ControlPath ~/.ssh/cm-%%r@%%h:%%p
     ControlPersist 10m

4. Composing with Unix pipes & scripts:
   cat prompt.md | cac send myrepo-codex         # pipe multi-line prompt safely
   cac wait myrepo-codex --for idle,waiting --peek
   cac ls --json | jq '.[] | select(.status=="waiting")'

5. Web UI + Agentic LLM HTTP API:
   cac serve --listen 127.0.0.1:7682             # open http://127.0.0.1:7682
   curl http://127.0.0.1:7682/llms.txt           # self-describing API guide for LLMs
   ssh -L 7682:127.0.0.1:7682 mybox              # access remote cac web UI safely over SSH
`, tmuxCmd, tmuxCmd, tmuxCmd, tmuxCmd)
}
