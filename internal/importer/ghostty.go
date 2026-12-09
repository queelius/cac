package importer

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/queelius/ntmux/internal/tmux"
)

// ActiveTTYWindow is how recently a TTY must have had output to be considered actively streaming.
const ActiveTTYWindow = 60 * time.Second

// Tab represents one discovered terminal tab/window under Ghostty.
type Tab struct {
	ShellPID      int      `json:"shell_pid"`
	TTY           string   `json:"tty"`
	TTYIdleSec    int64    `json:"tty_idle_sec"`
	Cwd           string   `json:"cwd"`
	ChildPID      int      `json:"child_pid,omitempty"`
	ChildComm     string   `json:"child_comm,omitempty"`
	ChildArgv     []string `json:"child_argv,omitempty"`
	WorkChildren  []string `json:"work_children,omitempty"`
	IsSelf        bool     `json:"is_self"`
	Active        bool     `json:"active"`
	ActiveReason  string   `json:"active_reason,omitempty"`
	SuggestedName string   `json:"suggested_name"`
	ResumeCmd     []string `json:"resume_cmd,omitempty"`
}

type procInfo struct {
	pid     int
	ppid    int
	comm    string
	cmdline []string
	cwd     string
	tty     string
}

// DiscoverGhosttyTabs inspects Linux /proc to find all open Ghostty shell tabs and their live activity.
func DiscoverGhosttyTabs() ([]Tab, error) {
	procs, err := readProcTable("/proc")
	if err != nil {
		return nil, err
	}

	byPID := make(map[int]*procInfo, len(procs))
	byPPID := make(map[int][]*procInfo)
	var ghosttyPIDs []int
	for i := range procs {
		p := &procs[i]
		byPID[p.pid] = p
		byPPID[p.ppid] = append(byPPID[p.ppid], p)
		if p.comm == "ghostty" || strings.HasPrefix(p.comm, "ghostty") {
			ghosttyPIDs = append(ghosttyPIDs, p.pid)
		}
	}

	selfAncestors := ancestorSet(os.Getpid(), byPID)
	now := time.Now()

	var tabs []Tab
	for _, gp := range ghosttyPIDs {
		for _, child := range byPPID[gp] {
			shell := unwrapToShell(child, byPPID)
			if shell == nil {
				continue
			}

			ttyIdle := int64(-1)
			if shell.tty != "" {
				if fi, err := os.Stat(shell.tty); err == nil {
					if d := int64(now.Sub(fi.ModTime()).Seconds()); d >= 0 {
						ttyIdle = d
					}
				}
			}

			tab := Tab{
				ShellPID:   shell.pid,
				TTY:        shortTTY(shell.tty),
				TTYIdleSec: ttyIdle,
				Cwd:        shell.cwd,
				IsSelf:     selfAncestors[shell.pid],
			}

			kids := byPPID[shell.pid]
			sort.Slice(kids, func(i, j int) bool { return kids[i].pid < kids[j].pid })
			if len(kids) > 0 {
				fg := pickForegroundChild(kids, selfAncestors)
				tab.ChildPID = fg.pid
				tab.ChildComm = fg.comm
				tab.ChildArgv = fg.cmdline
				if selfAncestors[fg.pid] {
					tab.IsSelf = true
				}
				tab.WorkChildren = findWorkDescendants(fg.pid, byPPID)
				tab.ResumeCmd = BuildResumeCmd(fg.comm, fg.cmdline)
			}

			classifyActivity(&tab)
			tabs = append(tabs, tab)
		}
	}

	AssignSuggestedNames(tabs)
	sort.Slice(tabs, func(i, j int) bool {
		if tabs[i].SuggestedName != tabs[j].SuggestedName {
			return tabs[i].SuggestedName < tabs[j].SuggestedName
		}
		return tabs[i].ShellPID < tabs[j].ShellPID
	})
	return tabs, nil
}

func classifyActivity(t *Tab) {
	if t.IsSelf {
		t.Active = true
		t.ActiveReason = "self"
		return
	}
	if len(t.WorkChildren) > 0 {
		t.Active = true
		t.ActiveReason = "running " + t.WorkChildren[0]
		return
	}
	if t.TTYIdleSec >= 0 && t.TTYIdleSec < int64(ActiveTTYWindow.Seconds()) {
		t.Active = true
		t.ActiveReason = fmt.Sprintf("tty active %ds ago", t.TTYIdleSec)
		return
	}
	t.Active = false
}

// isStandingSidecar returns true for long-lived agent infrastructure processes (MCP servers,
// language servers, browser bridges) that stay running even when an agent is completely idle.
func isStandingSidecar(p *procInfo) bool {
	joined := strings.ToLower(p.comm + " " + strings.Join(p.cmdline, " "))
	for _, kw := range []string{
		"memex",
		"mcp",
		"language_server",
		"antigravity",
		"chrome-extension",
		"extension-host",
		"node_modules",
		"playwright",
		"rip",
		"codex-mcp",
	} {
		if strings.Contains(joined, kw) {
			return true
		}
	}
	return false
}

func findWorkDescendants(pid int, byPPID map[int][]*procInfo) []string {
	var work []string
	var walk func(int)
	walk = func(cur int) {
		for _, c := range byPPID[cur] {
			if isStandingSidecar(c) {
				// Skip sidecars and their own helper children.
				continue
			}
			work = append(work, c.comm)
			walk(c.pid)
		}
	}
	walk(pid)
	return work
}

// BuildResumeCmd derives the safest resume/relaunch argv for a discovered foreground process.
func BuildResumeCmd(comm string, argv []string) []string {
	if len(argv) == 0 {
		if comm == "" {
			return nil
		}
		argv = []string{comm}
	}
	base := filepath.Base(argv[0])
	if comm == "agy" || base == "agy" {
		out := []string{"agy", "-c"}
		for _, a := range argv[1:] {
			if a == "-c" || a == "--continue" {
				continue
			}
			out = append(out, a)
		}
		return out
	}
	if comm == "claude" || base == "claude" {
		out := []string{"claude", "-c"}
		for _, a := range argv[1:] {
			if a == "-c" || a == "--continue" {
				continue
			}
			out = append(out, a)
		}
		return out
	}
	if comm == "codex" || base == "codex" {
		out := []string{"codex", "resume", "--last"}
		for _, a := range argv[1:] {
			if a == "resume" || a == "--last" {
				continue
			}
			out = append(out, a)
		}
		return out
	}
	if comm == "ssh" || base == "ssh" {
		cp := make([]string, len(argv))
		copy(cp, argv)
		return cp
	}
	return nil
}

// AssignSuggestedNames gives each tab a readable, unique cac session name.
func AssignSuggestedNames(tabs []Tab) {
	baseCount := make(map[string]int)
	for _, t := range tabs {
		base := tmux.SanitizeName(filepath.Base(t.Cwd))
		baseCount[base]++
	}

	used := make(map[string]int)
	for i := range tabs {
		base := tmux.SanitizeName(filepath.Base(tabs[i].Cwd))
		name := base
		if baseCount[base] > 1 {
			suffix := tabs[i].ChildComm
			if suffix == "" {
				suffix = "shell"
			}
			name = tmux.SanitizeName(base + "-" + suffix)
		}
		used[name]++
		if used[name] > 1 {
			name = fmt.Sprintf("%s-%d", name, used[name])
		}
		tabs[i].SuggestedName = name
	}
}

// StopProcess sends a graceful SIGTERM to a discovered child process.
func StopProcess(pid int) error {
	if pid <= 1 {
		return fmt.Errorf("refusing to signal pid %d", pid)
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

// CloseShell sends SIGHUP to an old shell process so its Ghostty tab closes cleanly.
func CloseShell(pid int) error {
	if pid <= 1 {
		return fmt.Errorf("refusing to signal pid %d", pid)
	}
	return syscall.Kill(pid, syscall.SIGHUP)
}

func readProcTable(procRoot string) ([]procInfo, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", procRoot, err)
	}
	var res []procInfo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		pdir := filepath.Join(procRoot, e.Name())
		statData, err := os.ReadFile(filepath.Join(pdir, "stat"))
		if err != nil {
			continue
		}
		comm, ppid, ok := parseProcStat(string(statData))
		if !ok {
			continue
		}
		var argv []string
		if raw, err := os.ReadFile(filepath.Join(pdir, "cmdline")); err == nil && len(raw) > 0 {
			for _, part := range bytes.Split(bytes.TrimRight(raw, "\x00"), []byte{0}) {
				argv = append(argv, string(part))
			}
		}
		cwd, _ := os.Readlink(filepath.Join(pdir, "cwd"))
		tty, _ := os.Readlink(filepath.Join(pdir, "fd", "0"))
		res = append(res, procInfo{
			pid:     pid,
			ppid:    ppid,
			comm:    comm,
			cmdline: argv,
			cwd:     cwd,
			tty:     tty,
		})
	}
	return res, nil
}

func parseProcStat(stat string) (comm string, ppid int, ok bool) {
	lp := strings.IndexByte(stat, '(')
	rp := strings.LastIndexByte(stat, ')')
	if lp < 0 || rp <= lp || rp+2 >= len(stat) {
		return "", 0, false
	}
	comm = stat[lp+1 : rp]
	fields := strings.Fields(stat[rp+2:])
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, false
	}
	return comm, ppid, true
}

func unwrapToShell(p *procInfo, byPPID map[int][]*procInfo) *procInfo {
	if isShellComm(p.comm) {
		kids := byPPID[p.pid]
		if len(kids) == 1 && isShellComm(kids[0].comm) && p.comm == "sh" {
			return kids[0]
		}
		return p
	}
	return nil
}

func isShellComm(c string) bool {
	switch c {
	case "sh", "bash", "zsh", "fish", "dash", "ksh", "nu", "elvish":
		return true
	default:
		return false
	}
}

func pickForegroundChild(kids []*procInfo, selfAncestors map[int]bool) *procInfo {
	for _, k := range kids {
		switch k.comm {
		case "agy", "claude", "codex", "ssh":
			return k
		}
	}
	for _, k := range kids {
		if !selfAncestors[k.pid] {
			return k
		}
	}
	return kids[len(kids)-1]
}

func ancestorSet(pid int, byPID map[int]*procInfo) map[int]bool {
	set := make(map[int]bool)
	cur := pid
	for i := 0; i < 64 && cur > 1; i++ {
		set[cur] = true
		p, ok := byPID[cur]
		if !ok || p.ppid == cur {
			break
		}
		cur = p.ppid
	}
	return set
}

func shortTTY(path string) string {
	return strings.TrimPrefix(path, "/dev/")
}
