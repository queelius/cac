package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/queelius/cac/internal/config"
	"github.com/queelius/cac/internal/meta"
)

const fieldSep = "\x1f"

// SessionRef identifies a tmux session on local or a remote SSH host.
// Canonical string format: "<name>" for local, "<name>@<host>" for remote.
type SessionRef struct {
	Name string `json:"name"`
	Host string `json:"host"`
}

func (r SessionRef) Normalized() SessionRef {
	if r.Host == "" {
		r.Host = "local"
	}
	return r
}

func (r SessionRef) String() string {
	r = r.Normalized()
	if r.Host == "local" {
		return r.Name
	}
	return r.Name + "@" + r.Host
}

// ParseRef parses "<name>" or "<name>@<host>" into a SessionRef.
func ParseRef(id string) SessionRef {
	id = strings.TrimSpace(id)
	if idx := strings.LastIndex(id, "@"); idx > 0 && idx < len(id)-1 {
		return SessionRef{
			Name: id[:idx],
			Host: id[idx+1:],
		}
	}
	return SessionRef{Name: id, Host: "local"}
}

// SanitizeName makes a session name safe for tmux targets and URL paths.
func SanitizeName(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if ok {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	res := strings.Trim(b.String(), "-_")
	if res == "" {
		return "session"
	}
	if len(res) > 48 {
		res = res[:48]
	}
	return res
}

// Session represents a live (or remain-on-exit) tmux session managed by cac.
type Session struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Host           string   `json:"host"`
	Agent          string   `json:"agent"`
	Status         Status   `json:"status"`
	Command        string   `json:"command"`
	LaunchCmd      string   `json:"launch_cmd,omitempty"`
	Cwd            string   `json:"cwd"`
	Project        string   `json:"project,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	GitBranch      string   `json:"git_branch,omitempty"`
	Note           string   `json:"note,omitempty"`
	RemoteURL      string   `json:"remote_url,omitempty"`
	Pinned         bool     `json:"pinned,omitempty"`
	PaneID         string   `json:"pane_id"`
	Dead           bool     `json:"dead"`
	ExitCode       int      `json:"exit_code,omitempty"`
	Attached       int      `json:"attached"`
	CreatedAt      int64    `json:"created_at"`
	LastActivityAt int64    `json:"last_activity_at"`
	IdleSeconds    int64    `json:"idle_seconds"`
	Width          int      `json:"width"`
	Height         int      `json:"height"`
	Tail           []string `json:"tail,omitempty"`
}

// HostError records an unreachable remote host during multi-host listing.
type HostError struct {
	Host  string `json:"host"`
	Error string `json:"error"`
}

// NewOptions configures creation of a new tmux session.
type NewOptions struct {
	Name   string
	Host   string
	Agent  string // preset name or label (e.g. "claude", "codex", "agy", "shell")
	Cwd    string
	Cmd    []string
	Env    map[string]string
	Note   string
	Width  int
	Height int
}

// Client provides structured operations over local and SSH-federated tmux servers.
type Client struct {
	Cfg    *config.Config
	Runner Runner
	Meta   *meta.Store
	Now    func() time.Time
}

func NewClient(cfg *config.Config, runner Runner) *Client {
	return &Client{
		Cfg:    cfg,
		Runner: runner,
		Meta:   meta.Open(""),
		Now:    time.Now,
	}
}

// EnsureTmuxConf writes the default embedded tmux.conf if it does not yet exist.
func (c *Client) EnsureTmuxConf() (string, error) {
	path := c.Cfg.TmuxConf
	if path == "" {
		return "", nil
	}
	if _, err := os.Stat(path); err == nil {
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(DefaultTmuxConf), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// ListSessions lists all sessions on a single host ("local" or SSH host name).
// If includeScreen is true, it captures recent lines to compute richer status and Tail previews.
func (c *Client) ListSessions(ctx context.Context, host string, includeScreen bool) ([]Session, error) {
	if isLocal(host) {
		host = "local"
	}

	format := strings.Join([]string{
		"#{session_name}",
		"#{pane_id}",
		"#{pane_current_path}",
		"#{pane_current_command}",
		"#{pane_dead}",
		"#{pane_dead_status}",
		"#{session_created}",
		"#{session_activity}",
		"#{session_attached}",
		"#{@cac_agent}",
		"#{@cac_status}",
		"#{@cac_status_ts}",
		"#{@cac_cmd}",
		"#{@cac_note}",
		"#{@cac_pinned}",
		"#{@cac_project}",
		"#{@cac_tags}",
		"#{@cac_remote_url}",
		"#{pane_width}",
		"#{pane_height}",
	}, fieldSep)

	stdout, stderr, err := c.Runner.Run(ctx, host, nil, "list-panes", "-a", "-f", "#{&&:#{window_active},#{pane_active}}", "-F", format)
	if err != nil {
		if isNoServerErr(stderr) || isNoServerErr(err.Error()) {
			return []Session{}, nil
		}
		return nil, fmt.Errorf("list sessions on %s: %w (%s)", host, err, strings.TrimSpace(stderr))
	}

	now := c.Now()
	nowSec := now.Unix()
	seen := make(map[string]bool)
	var sessions []Session

	type hookInfo struct {
		status string
		ts     int64
	}
	hooks := make(map[string]hookInfo)

	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, fieldSep)
		if len(parts) < 20 {
			continue
		}
		name := parts[0]
		if seen[name] {
			continue
		}
		seen[name] = true

		dead := parts[4] == "1"
		exitCode, _ := strconv.Atoi(parts[5])
		created, _ := strconv.ParseInt(parts[6], 10, 64)
		activity, _ := strconv.ParseInt(parts[7], 10, 64)
		attached, _ := strconv.Atoi(parts[8])
		agent := parts[9]
		if agent == "" || agent == "shell" {
			agent = parts[3] // dynamically track active foreground command (e.g. claude, codex, agy)
		}
		hookStatus := parts[10]
		hookTS, _ := strconv.ParseInt(parts[11], 10, 64)
		launchCmd := parts[12]
		note := parts[13]
		pinned := parts[14] == "1" || parts[14] == "true"
		tmuxProject := strings.TrimSpace(parts[15])
		tmuxTags := meta.ParseTagCSV(parts[16])
		remoteURL := strings.TrimSpace(parts[17])
		width, _ := strconv.Atoi(parts[18])
		height, _ := strconv.Atoi(parts[19])

		idleSec := int64(0)
		if activity > 0 && nowSec >= activity {
			idleSec = nowSec - activity
		}

		ref := SessionRef{Name: name, Host: host}
		proj := tmuxProject
		tags := tmuxTags
		if c.Meta != nil {
			proj, tags = c.Meta.Lookup(ref.String(), parts[2], tmuxProject, tmuxTags)
		}
		s := Session{
			ID:             ref.String(),
			Name:           name,
			Host:           host,
			Agent:          agent,
			Command:        parts[3],
			LaunchCmd:      launchCmd,
			Cwd:            parts[2],
			Project:        proj,
			Tags:           tags,
			Note:           note,
			RemoteURL:      remoteURL,
			Pinned:         pinned,
			PaneID:         parts[1],
			Dead:           dead,
			ExitCode:       exitCode,
			Attached:       attached,
			CreatedAt:      created,
			LastActivityAt: activity,
			IdleSeconds:    idleSec,
			Width:          width,
			Height:         height,
		}
		hooks[name] = hookInfo{status: hookStatus, ts: hookTS}
		sessions = append(sessions, s)
	}

	if len(sessions) > 0 {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 10)
		for i := range sessions {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				if host == "local" && sessions[idx].Cwd != "" {
					branch, root := detectGitInfo(sessions[idx].Cwd)
					sessions[idx].GitBranch = branch
					if sessions[idx].Project == "" {
						if root != "" {
							sessions[idx].Project = filepath.Base(root)
						} else {
							sessions[idx].Project = filepath.Base(sessions[idx].Cwd)
						}
					}
				} else if sessions[idx].Project == "" && sessions[idx].Cwd != "" {
					sessions[idx].Project = filepath.Base(sessions[idx].Cwd)
				}

				hi := hooks[sessions[idx].Name]
				if includeScreen {
					ref := SessionRef{Name: sessions[idx].Name, Host: host}
					screen, err := c.CapturePane(ctx, ref, 60, false)
					if err == nil {
						sessions[idx].Status = ClassifyStatus(sessions[idx].Dead, hi.status, hi.ts, sessions[idx].LastActivityAt, screen, now)
						sessions[idx].Tail = TailPreview(screen, 4)
						if u := DetectRemoteURL(screen); u != "" && u != sessions[idx].RemoteURL {
							sessions[idx].RemoteURL = u
							_ = c.SetOption(ctx, ref, "@cac_remote_url", u)
						}
					} else {
						sessions[idx].Status = ClassifyStatus(sessions[idx].Dead, hi.status, hi.ts, sessions[idx].LastActivityAt, "", now)
					}
				} else {
					sessions[idx].Status = ClassifyStatus(sessions[idx].Dead, hi.status, hi.ts, sessions[idx].LastActivityAt, "", now)
				}
			}(i)
		}
		wg.Wait()
	}

	sortSessions(sessions)
	return sessions, nil
}

// ListAllHosts queries local and all configured remote SSH hosts in parallel.
func (c *Client) ListAllHosts(ctx context.Context, includeScreen bool) ([]Session, []HostError) {
	hosts := append([]string{"local"}, c.Cfg.HostNames()...)
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		all      []Session
		hostErrs []HostError
	)

	for _, h := range hosts {
		wg.Add(1)
		go func(host string) {
			defer wg.Done()
			hCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			list, err := c.ListSessions(hCtx, host, includeScreen)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				hostErrs = append(hostErrs, HostError{Host: host, Error: err.Error()})
				return
			}
			all = append(all, list...)
		}(h)
	}
	wg.Wait()

	sortSessions(all)
	sort.Slice(hostErrs, func(i, j int) bool { return hostErrs[i].Host < hostErrs[j].Host })
	return all, hostErrs
}

// GetSession returns one session with its live classified status and tail.
func (c *Client) GetSession(ctx context.Context, ref SessionRef) (*Session, error) {
	ref = ref.Normalized()
	list, err := c.ListSessions(ctx, ref.Host, true)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == ref.Name {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("session %q not found", ref.String())
}

// NewSession spawns a new detached tmux session with cac metadata.
func (c *Client) NewSession(ctx context.Context, opts NewOptions) (*Session, error) {
	host := opts.Host
	if isLocal(host) {
		host = "local"
	}

	cwd := opts.Cwd
	if cwd == "" && host == "local" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	} else if cwd == "" && host != "local" {
		cwd = c.Cfg.ResolveHost(host).DefaultDir
	}

	name := opts.Name
	if name == "" {
		base := "shell"
		if cwd != "" {
			base = filepath.Base(cwd)
		}
		if opts.Agent != "" && opts.Agent != "shell" {
			name = SanitizeName(base + "-" + opts.Agent)
		} else {
			name = SanitizeName(base)
		}
	} else {
		name = SanitizeName(name)
	}

	// Ensure name uniqueness on target host
	existing, _ := c.ListSessions(ctx, host, false)
	used := make(map[string]bool, len(existing))
	for _, s := range existing {
		used[s.Name] = true
	}
	if used[name] {
		for n := 2; n < 1000; n++ {
			candidate := fmt.Sprintf("%s-%d", name, n)
			if !used[candidate] {
				name = candidate
				break
			}
		}
	}

	w := opts.Width
	if w <= 0 {
		w = 160
	}
	h := opts.Height
	if h <= 0 {
		h = 48
	}

	var args []string
	if host == "local" {
		if confPath, err := c.EnsureTmuxConf(); err == nil && confPath != "" {
			args = append(args, "-f", confPath)
		}
	}
	args = append(args, "new-session", "-d", "-s", name, "-x", strconv.Itoa(w), "-y", strconv.Itoa(h))
	if cwd != "" {
		args = append(args, "-c", cwd)
	}
	for k, v := range opts.Env {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, "-e", "CAC_SESSION="+SessionRef{Name: name, Host: host}.String())

	launchCmdStr := ""
	if len(opts.Cmd) > 0 {
		launchCmdStr = joinShellQuoted(opts.Cmd)
		// Run via shell command string so PATH/aliases/env behave naturally in tmux.
		args = append(args, launchCmdStr)
	}

	if _, stderr, err := c.Runner.Run(ctx, host, nil, args...); err != nil {
		return nil, fmt.Errorf("create session %s on %s: %w (%s)", name, host, err, strings.TrimSpace(stderr))
	}

	// Ensure remain-on-exit is active even on remote hosts without our tmux.conf
	_, _, _ = c.Runner.Run(ctx, host, nil, "set-option", "-t", name, "remain-on-exit", "on")

	// Store metadata directly on the tmux session
	ref := SessionRef{Name: name, Host: host}
	if opts.Agent != "" && opts.Agent != "shell" {
		_ = c.SetOption(ctx, ref, "@cac_agent", opts.Agent)
	}
	if launchCmdStr != "" {
		_ = c.SetOption(ctx, ref, "@cac_cmd", launchCmdStr)
	}
	if opts.Note != "" {
		_ = c.SetOption(ctx, ref, "@cac_note", opts.Note)
	}

	return c.GetSession(ctx, ref)
}

// CapturePane reads recent lines from the session's active pane.
func (c *Client) CapturePane(ctx context.Context, ref SessionRef, lines int, ansi bool) (string, error) {
	ref = ref.Normalized()
	if lines <= 0 {
		lines = 100
	}
	args := []string{"capture-pane", "-t", ref.Name, "-p", "-J", "-S", fmt.Sprintf("-%d", lines)}
	if ansi {
		args = append(args, "-e")
	}
	stdout, stderr, err := c.Runner.Run(ctx, ref.Host, nil, args...)
	if err != nil {
		return "", fmt.Errorf("capture %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

// SendText safely injects arbitrary (even multi-line) text via tmux load-buffer + paste-buffer.
// If pressEnter is true, sends Enter after a short settle delay so TUI apps submit cleanly.
func (c *Client) SendText(ctx context.Context, ref SessionRef, text string, pressEnter bool) error {
	ref = ref.Normalized()
	if text != "" {
		bufName := "cac-" + randomHex(4)
		if _, stderr, err := c.Runner.Run(ctx, ref.Host, strings.NewReader(text), "load-buffer", "-b", bufName, "-"); err != nil {
			return fmt.Errorf("load-buffer for %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
		}
		if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "paste-buffer", "-d", "-p", "-b", bufName, "-t", ref.Name); err != nil {
			return fmt.Errorf("paste-buffer to %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
		}
		if pressEnter {
			time.Sleep(60 * time.Millisecond)
		}
	}
	if pressEnter {
		return c.SendKeys(ctx, ref, "Enter")
	}
	return nil
}

// SendKeys sends tmux key names (e.g., "C-c", "Escape", "Enter", "Up", "y") to the session.
func (c *Client) SendKeys(ctx context.Context, ref SessionRef, keys ...string) error {
	ref = ref.Normalized()
	if len(keys) == 0 {
		return nil
	}
	args := append([]string{"send-keys", "-t", ref.Name}, keys...)
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, args...); err != nil {
		return fmt.Errorf("send-keys to %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// KillSession terminates the session.
func (c *Client) KillSession(ctx context.Context, ref SessionRef) error {
	ref = ref.Normalized()
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "kill-session", "-t", ref.Name); err != nil {
		return fmt.Errorf("kill %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// RestartSession respawns the session's active pane with its original command.
func (c *Client) RestartSession(ctx context.Context, ref SessionRef) error {
	ref = ref.Normalized()
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "respawn-pane", "-k", "-t", ref.Name); err != nil {
		return fmt.Errorf("restart %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// RenameSession renames a tmux session on its host and returns the updated Session.
func (c *Client) RenameSession(ctx context.Context, ref SessionRef, newName string) (*Session, error) {
	ref = ref.Normalized()
	clean := SanitizeName(newName)
	if clean == "" {
		return nil, fmt.Errorf("invalid new name %q", newName)
	}
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "rename-session", "-t", ref.Name, clean); err != nil {
		return nil, fmt.Errorf("rename %s to %s: %w (%s)", ref.String(), clean, err, strings.TrimSpace(stderr))
	}
	newRef := SessionRef{Name: clean, Host: ref.Host}
	_, _, _ = c.Runner.Run(ctx, ref.Host, nil, "set-environment", "-t", clean, "CAC_SESSION", newRef.String())
	if c.Meta != nil {
		_ = c.Meta.RenameSession(ref.String(), newRef.String())
	}
	return c.GetSession(ctx, newRef)
}

// SetOption sets a tmux session user option (e.g. @cac_status, @cac_note).
func (c *Client) SetOption(ctx context.Context, ref SessionRef, key, value string) error {
	ref = ref.Normalized()
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "set-option", "-t", ref.Name, key, value); err != nil {
		return fmt.Errorf("set-option %s on %s: %w (%s)", key, ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// SetStatus records an explicit status hook on a session (e.g., called from Claude Code hooks).
func (c *Client) SetStatus(ctx context.Context, ref SessionRef, status Status) error {
	if err := c.SetOption(ctx, ref, "@cac_status", string(status)); err != nil {
		return err
	}
	return c.SetOption(ctx, ref, "@cac_status_ts", strconv.FormatInt(c.Now().Unix(), 10))
}

// SetPinned pins or unpins a session via the @cac_pinned tmux option.
func (c *Client) SetPinned(ctx context.Context, ref SessionRef, pinned bool) error {
	val := "0"
	if pinned {
		val = "1"
	}
	return c.SetOption(ctx, ref, "@cac_pinned", val)
}

// SetNote sets or clears the @cac_note user option on a session.
func (c *Client) SetNote(ctx context.Context, ref SessionRef, note string) error {
	return c.SetOption(ctx, ref, "@cac_note", strings.TrimSpace(note))
}

// SetProject sets a persistent project label on the session and its directory.
func (c *Client) SetProject(ctx context.Context, ref SessionRef, project string) error {
	ref = ref.Normalized()
	project = strings.TrimSpace(project)
	if err := c.SetOption(ctx, ref, "@cac_project", project); err != nil {
		return err
	}
	if c.Meta != nil {
		cwd := ""
		if sess, err := c.GetSession(ctx, ref); err == nil {
			cwd = sess.Cwd
		}
		return c.Meta.SetProject(ref.String(), cwd, project)
	}
	return nil
}

// SetTags replaces the tags on a session (persisted in tmux and meta.json).
func (c *Client) SetTags(ctx context.Context, ref SessionRef, tags []string) ([]string, error) {
	ref = ref.Normalized()
	clean := meta.NormalizeTags(tags)
	if err := c.SetOption(ctx, ref, "@cac_tags", strings.Join(clean, ",")); err != nil {
		return nil, err
	}
	if c.Meta != nil {
		cwd := ""
		if sess, err := c.GetSession(ctx, ref); err == nil {
			cwd = sess.Cwd
		}
		return c.Meta.SetTags(ref.String(), cwd, clean)
	}
	return clean, nil
}

// AddTags appends tags to a session (persisted in tmux and meta.json).
func (c *Client) AddTags(ctx context.Context, ref SessionRef, tags []string) ([]string, error) {
	ref = ref.Normalized()
	sess, err := c.GetSession(ctx, ref)
	if err != nil {
		return nil, err
	}
	merged := meta.NormalizeTags(append(append([]string{}, sess.Tags...), tags...))
	if err := c.SetOption(ctx, ref, "@cac_tags", strings.Join(merged, ",")); err != nil {
		return nil, err
	}
	if c.Meta != nil {
		return c.Meta.AddTags(ref.String(), sess.Cwd, merged)
	}
	return merged, nil
}

// RemoveTags removes tags from a session (persisted in tmux and meta.json).
func (c *Client) RemoveTags(ctx context.Context, ref SessionRef, tags []string) ([]string, error) {
	ref = ref.Normalized()
	sess, err := c.GetSession(ctx, ref)
	if err != nil {
		return nil, err
	}
	rem := make(map[string]bool, len(tags))
	for _, t := range meta.NormalizeTags(tags) {
		rem[t] = true
	}
	var kept []string
	for _, t := range sess.Tags {
		if !rem[t] {
			kept = append(kept, t)
		}
	}
	if err := c.SetOption(ctx, ref, "@cac_tags", strings.Join(kept, ",")); err != nil {
		return nil, err
	}
	if c.Meta != nil {
		return c.Meta.RemoveTags(ref.String(), sess.Cwd, tags)
	}
	return kept, nil
}

// WaitForStatus polls a session until its status matches any target status or ctx expires.
func (c *Client) WaitForStatus(ctx context.Context, ref SessionRef, targets []Status, pollInterval time.Duration) (*Session, bool, error) {
	if len(targets) == 0 {
		targets = []Status{StatusIdle, StatusWaiting, StatusExited}
	}
	if pollInterval <= 0 {
		pollInterval = 750 * time.Millisecond
	}
	targetSet := make(map[Status]bool, len(targets))
	for _, t := range targets {
		targetSet[t] = true
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		sess, err := c.GetSession(ctx, ref)
		if err != nil {
			return nil, false, err
		}
		if targetSet[sess.Status] {
			return sess, true, nil
		}
		select {
		case <-ctx.Done():
			return sess, false, nil
		case <-ticker.C:
		}
	}
}

func sortSessions(sessions []Session) {
	// Stable, predictable ordering: pinned first, then local before remote, then alphabetical by name.
	// Sessions never jump around under the user's cursor when status changes.
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].Pinned != sessions[j].Pinned {
			return sessions[i].Pinned
		}
		if sessions[i].Host != sessions[j].Host {
			if sessions[i].Host == "local" {
				return true
			}
			if sessions[j].Host == "local" {
				return false
			}
			return sessions[i].Host < sessions[j].Host
		}
		return sessions[i].Name < sessions[j].Name
	})
}

func isNoServerErr(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "no server running") ||
		strings.Contains(l, "error connecting to") ||
		strings.Contains(l, "can't find session")
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func detectGitInfo(dir string) (branch string, topLevel string) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return "", ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) >= 1 {
		branch = strings.TrimSpace(lines[0])
	}
	if len(lines) >= 2 {
		topLevel = strings.TrimSpace(lines[1])
	}
	return branch, topLevel
}
