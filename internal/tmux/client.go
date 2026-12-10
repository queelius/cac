package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/meta"
)

// Pure 7-bit printable ASCII field separator (tmux 3.4 escapes control chars like \x1f to \037).
const fieldSep = "||~||"

// listPaneFields is the number of fields in the list-panes format below.
const listPaneFields = 27

// textField returns a tmux format for a free-text variable with any occurrence of the field
// separator replaced by a space. Pane titles are set by whatever runs in the pane (OSC 2), so
// without this a program could print a title that overwrites the fields after it: status, note,
// tags and the remote-control URL.
func textField(name string) string {
	return "#{s/[|][|]~[|][|]/ /:" + name + "}"
}

// SafeRemoteURL returns u only when it is an absolute http(s) URL with a host, else "". The value
// ends up in a link's href, so javascript:, data: and friends must never get through.
func SafeRemoteURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" || strings.ContainsAny(u, " \t\r\n\"'<>`") {
		return ""
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return ""
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return ""
	}
	return u
}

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

// Pane represents one native tmux pane inside a window.
type Pane struct {
	ID       string `json:"id"` // tmux pane_id e.g. "%0"
	Index    int    `json:"index"`
	Active   bool   `json:"active"`
	Command  string `json:"command"`
	Cwd      string `json:"cwd"`
	Title    string `json:"title,omitempty"`
	Dead     bool   `json:"dead,omitempty"`
	ExitCode int    `json:"exit_code,omitempty"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

// Window represents one native tmux window inside a session.
type Window struct {
	Index  int    `json:"index"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
	Panes  []Pane `json:"panes"`
}

// Session represents a live tmux session with its native windows and panes.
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
	Windows        []Window `json:"windows,omitempty"`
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
	Agent  string
	Cwd    string
	Cmd    []string
	Env    map[string]string
	Note   string
	Tags   []string
	Width  int
	Height int
}

type screenCacheEntry struct {
	paneID       string
	lastActivity int64
	capturedAt   int64 // unix second the capture started
	dead         bool
	screen       string
	tail         []string
}

// validFor reports whether this capture still shows s's active pane. tmux activity
// timestamps have 1s resolution, so a capture started in the same second as the last
// activity may have missed later output in that second and is never trusted.
func (ce screenCacheEntry) validFor(s Session) bool {
	return ce.paneID == s.PaneID &&
		ce.lastActivity == s.LastActivityAt &&
		ce.dead == s.Dead &&
		ce.capturedAt > ce.lastActivity
}

// Client provides structured operations over local and SSH-federated tmux servers.
type Client struct {
	Cfg              *config.Config
	Runner           Runner
	Meta             *meta.Store
	Now              func() time.Time
	screenMu         sync.Mutex
	screenCache      map[string]screenCacheEntry
	hostCacheMu      sync.Mutex
	lastHostSessions map[string][]Session // preserved across transient SSH poll failures
}

func NewClient(cfg *config.Config, runner Runner) *Client {
	return &Client{
		Cfg:              cfg,
		Runner:           runner,
		Meta:             meta.Open(""),
		Now:              time.Now,
		screenCache:      map[string]screenCacheEntry{},
		lastHostSessions: map[string][]Session{},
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

// ListSessions lists all sessions (with their full native windows & panes tree) on a single host.
func (c *Client) ListSessions(ctx context.Context, host string, includeScreen bool) ([]Session, error) {
	if isLocal(host) {
		host = "local"
	}

	format := strings.Join([]string{
		textField("session_name"),         // 0
		"#{window_index}",                 // 1
		textField("window_name"),          // 2
		"#{window_active}",                // 3
		"#{pane_id}",                      // 4
		"#{pane_index}",                   // 5
		"#{pane_active}",                  // 6
		textField("pane_title"),           // 7
		textField("pane_current_path"),    // 8
		textField("pane_current_command"), // 9
		"#{pane_dead}",                    // 10
		"#{pane_dead_status}",             // 11
		"#{session_created}",              // 12
		"#{session_activity}",             // 13
		"#{session_attached}",             // 14
		textField("@ntmux_agent"),         // 15
		textField("@ntmux_status"),        // 16
		textField("@ntmux_status_ts"),     // 17
		textField("@ntmux_cmd"),           // 18
		textField("@ntmux_note"),          // 19
		textField("@ntmux_pinned"),        // 20
		textField("@ntmux_project"),       // 21
		textField("@ntmux_tags"),          // 22
		textField("@ntmux_remote_url"),    // 23
		"#{pane_width}",                   // 24
		"#{pane_height}",                  // 25
		"#{window_activity}",              // 26: updated on pane output even when detached (session_activity is not)
	}, fieldSep)

	stdout, stderr, err := c.Runner.Run(ctx, host, nil, "list-panes", "-a", "-F", format)
	if err != nil {
		if isNoServerErr(stderr) || isNoServerErr(err.Error()) {
			return []Session{}, nil
		}
		return nil, fmt.Errorf("list sessions on %s: %w (%s)", host, err, strings.TrimSpace(stderr))
	}

	now := c.Now()
	nowSec := now.Unix()

	type hookInfo struct {
		status string
		ts     int64
	}
	type sessBuilder struct {
		sess       Session
		hasPrimary bool
		windows    map[int]*Window
		hook       hookInfo
	}

	builders := make(map[string]*sessBuilder)
	order := make([]string, 0)

	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, fieldSep)
		if len(parts) != listPaneFields {
			// A value that still smuggled in a separator (or a newline) would shift every later
			// field. Drop the row rather than trust attacker-positioned values.
			continue
		}

		name := parts[0]
		winIdx, _ := strconv.Atoi(parts[1])
		winName := parts[2]
		winActive := parts[3] == "1"
		paneID := parts[4]
		paneIdx, _ := strconv.Atoi(parts[5])
		paneActive := parts[6] == "1"
		paneTitle := parts[7]
		cwd := parts[8]
		cmd := parts[9]
		dead := parts[10] == "1"
		exitCode, _ := strconv.Atoi(parts[11])
		created, _ := strconv.ParseInt(parts[12], 10, 64)
		activity, _ := strconv.ParseInt(parts[13], 10, 64)
		attached, _ := strconv.Atoi(parts[14])
		agentOpt := parts[15]
		hookStatus := parts[16]
		hookTS, _ := strconv.ParseInt(parts[17], 10, 64)
		launchCmd := parts[18]
		note := parts[19]
		pinned := parts[20] == "1" || parts[20] == "true"
		tmuxProject := strings.TrimSpace(parts[21])
		tmuxTags := meta.ParseTagCSV(parts[22])
		remoteURL := SafeRemoteURL(parts[23])
		width, _ := strconv.Atoi(parts[24])
		height, _ := strconv.Atoi(parts[25])
		if winActivity, _ := strconv.ParseInt(parts[26], 10, 64); winActivity > activity {
			// Output in a detached session moves only window_activity, so the session's
			// real last activity is the newest of the two.
			activity = winActivity
		}

		pane := Pane{
			ID:       paneID,
			Index:    paneIdx,
			Active:   paneActive,
			Command:  cmd,
			Cwd:      cwd,
			Title:    paneTitle,
			Dead:     dead,
			ExitCode: exitCode,
			Width:    width,
			Height:   height,
		}

		b, ok := builders[name]
		if !ok {
			idleSec := int64(0)
			if activity > 0 && nowSec >= activity {
				idleSec = nowSec - activity
			}
			ref := SessionRef{Name: name, Host: host}
			// Live session annotations are owned by tmux user options (@ntmux_project, @ntmux_tags).
			b = &sessBuilder{
				sess: Session{
					ID:             ref.String(),
					Name:           name,
					Host:           host,
					LaunchCmd:      launchCmd,
					Project:        tmuxProject,
					Tags:           tmuxTags,
					Note:           note,
					RemoteURL:      remoteURL,
					Pinned:         pinned,
					Attached:       attached,
					CreatedAt:      created,
					LastActivityAt: activity,
					IdleSeconds:    idleSec,
				},
				windows: map[int]*Window{},
				hook:    hookInfo{status: hookStatus, ts: hookTS},
			}
			builders[name] = b
			order = append(order, name)
		}

		w, wok := b.windows[winIdx]
		if !wok {
			w = &Window{Index: winIdx, Name: winName, Active: winActive}
			b.windows[winIdx] = w
		}
		w.Panes = append(w.Panes, pane)
		if activity > b.sess.LastActivityAt {
			b.sess.LastActivityAt = activity
			b.sess.IdleSeconds = 0
			if nowSec >= activity {
				b.sess.IdleSeconds = nowSec - activity
			}
		}

		// Populate session's active pane summary from the active window's active pane (or first pane fallback).
		if (!b.hasPrimary) || (winActive && paneActive) {
			agent := agentOpt
			if agent == "" || agent == "shell" {
				agent = cmd
			}
			b.sess.Agent = agent
			b.sess.Command = cmd
			b.sess.Cwd = cwd
			b.sess.PaneID = paneID
			b.sess.Dead = dead
			b.sess.ExitCode = exitCode
			b.sess.Width = width
			b.sess.Height = height
			if winActive && paneActive {
				b.hasPrimary = true
			}
		}
	}

	sessions := make([]Session, 0, len(order))
	hooks := make(map[string]hookInfo, len(order))
	for _, name := range order {
		b := builders[name]
		winKeys := make([]int, 0, len(b.windows))
		for k := range b.windows {
			winKeys = append(winKeys, k)
		}
		sort.Ints(winKeys)
		for _, wk := range winKeys {
			w := b.windows[wk]
			sort.Slice(w.Panes, func(i, j int) bool { return w.Panes[i].Index < w.Panes[j].Index })
			b.sess.Windows = append(b.sess.Windows, *w)
		}
		hooks[name] = b.hook
		sessions = append(sessions, b.sess)
	}

	if len(sessions) > 0 {
		// Prune screenCache entries for sessions that no longer exist on this host.
		activeKeys := make(map[string]bool, len(sessions))
		for i := range sessions {
			activeKeys[host+"\x00"+sessions[i].Name] = true
		}
		c.screenMu.Lock()
		prefix := host + "\x00"
		for k := range c.screenCache {
			if strings.HasPrefix(k, prefix) && !activeKeys[k] {
				delete(c.screenCache, k)
			}
		}
		c.screenMu.Unlock()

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
					cacheKey := host + "\x00" + sessions[idx].Name
					var (
						screen string
						tail   []string
						hit    bool
					)
					c.screenMu.Lock()
					if c.screenCache != nil {
						if ce, ok := c.screenCache[cacheKey]; ok && ce.validFor(sessions[idx]) {
							screen = ce.screen
							tail = ce.tail
							hit = true
						}
					}
					c.screenMu.Unlock()

					if hit {
						sessions[idx].Status = ClassifyStatus(sessions[idx].Dead, hi.status, hi.ts, sessions[idx].LastActivityAt, screen, now)
						sessions[idx].Tail = tail
					} else {
						capturedAt := c.Now().Unix()
						target := sessions[idx].PaneID
						if target == "" {
							target = ref.Name
						}
						captured, err := c.captureTarget(ctx, ref.Host, target, ScreenCaptureLines, false)
						if err == nil {
							tail = TailPreview(captured, 4)
							sessions[idx].Status = ClassifyStatus(sessions[idx].Dead, hi.status, hi.ts, sessions[idx].LastActivityAt, captured, now)
							sessions[idx].Tail = tail
							c.screenMu.Lock()
							if c.screenCache == nil {
								c.screenCache = map[string]screenCacheEntry{}
							}
							c.screenCache[cacheKey] = screenCacheEntry{
								paneID:       sessions[idx].PaneID,
								lastActivity: sessions[idx].LastActivityAt,
								capturedAt:   capturedAt,
								dead:         sessions[idx].Dead,
								screen:       captured,
								tail:         tail,
							}
							c.screenMu.Unlock()
							if u := DetectRemoteURL(captured); u != "" && u != sessions[idx].RemoteURL {
								sessions[idx].RemoteURL = u
								_ = c.SetOption(ctx, ref, "@ntmux_remote_url", u)
							}
						} else {
							sessions[idx].Status = ClassifyStatus(sessions[idx].Dead, hi.status, hi.ts, sessions[idx].LastActivityAt, "", now)
						}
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
				// Keep the last successful inventory for this host so a transient SSH blip
				// never disconnects healthy live terminals in the browser.
				c.hostCacheMu.Lock()
				if prev := c.lastHostSessions[host]; len(prev) > 0 {
					all = append(all, prev...)
				}
				c.hostCacheMu.Unlock()
				return
			}
			c.hostCacheMu.Lock()
			if c.lastHostSessions == nil {
				c.lastHostSessions = map[string][]Session{}
			}
			cp := make([]Session, len(list))
			copy(cp, list)
			c.lastHostSessions[host] = cp
			c.hostCacheMu.Unlock()
			all = append(all, list...)
		}(h)
	}
	wg.Wait()

	sortSessions(all)
	sort.Slice(hostErrs, func(i, j int) bool { return hostErrs[i].Host < hostErrs[j].Host })
	return all, hostErrs
}

// GetSession returns one session with its live classified status, windows, panes, and tail.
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

// NewSession spawns a new detached tmux session.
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
	args = append(args, "-e", "NTMUX_SESSION="+SessionRef{Name: name, Host: host}.String())

	launchCmdStr := ""
	if len(opts.Cmd) > 0 {
		launchCmdStr = joinShellQuoted(opts.Cmd)
		args = append(args, launchCmdStr)
	}

	if _, stderr, err := c.Runner.Run(ctx, host, nil, args...); err != nil {
		return nil, fmt.Errorf("create session %s on %s: %w (%s)", name, host, err, strings.TrimSpace(stderr))
	}

	_, _, _ = c.Runner.Run(ctx, host, nil, "set-option", "-t", name, "remain-on-exit", "on")

	ref := SessionRef{Name: name, Host: host}
	if opts.Agent != "" && opts.Agent != "shell" {
		_ = c.SetOption(ctx, ref, "@ntmux_agent", opts.Agent)
	}
	if launchCmdStr != "" {
		_ = c.SetOption(ctx, ref, "@ntmux_cmd", launchCmdStr)
	}
	if opts.Note != "" {
		_ = c.SetOption(ctx, ref, "@ntmux_note", opts.Note)
	}
	if len(opts.Tags) > 0 {
		if clean := meta.NormalizeTags(opts.Tags); len(clean) > 0 {
			_ = c.SetOption(ctx, ref, "@ntmux_tags", strings.Join(clean, ","))
		}
	}

	return c.GetSession(ctx, ref)
}

// Native tmux window & pane operations

func (c *Client) NewWindow(ctx context.Context, ref SessionRef, name, cwd string, cmd []string) error {
	ref = ref.Normalized()
	args := []string{"new-window", "-t", ref.Name + ":"}
	if strings.TrimSpace(name) != "" {
		args = append(args, "-n", strings.TrimSpace(name))
	}
	if strings.TrimSpace(cwd) != "" {
		args = append(args, "-c", strings.TrimSpace(cwd))
	}
	if len(cmd) > 0 {
		args = append(args, joinShellQuoted(cmd))
	}
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, args...); err != nil {
		return fmt.Errorf("new-window in %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c *Client) SelectWindow(ctx context.Context, ref SessionRef, winIndex int) error {
	ref = ref.Normalized()
	target := fmt.Sprintf("%s:%d", ref.Name, winIndex)
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "select-window", "-t", target); err != nil {
		return fmt.Errorf("select-window %s: %w (%s)", target, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c *Client) RenameWindow(ctx context.Context, ref SessionRef, winIndex int, newName string) error {
	ref = ref.Normalized()
	target := fmt.Sprintf("%s:%d", ref.Name, winIndex)
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "rename-window", "-t", target, "--", strings.TrimSpace(newName)); err != nil {
		return fmt.Errorf("rename-window %s: %w (%s)", target, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c *Client) KillWindow(ctx context.Context, ref SessionRef, winIndex int) error {
	ref = ref.Normalized()
	target := fmt.Sprintf("%s:%d", ref.Name, winIndex)
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "kill-window", "-t", target); err != nil {
		return fmt.Errorf("kill-window %s: %w (%s)", target, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c *Client) SplitPane(ctx context.Context, ref SessionRef, horizontal bool, cwd string, cmd []string) error {
	ref = ref.Normalized()
	flag := "-v"
	if horizontal {
		flag = "-h"
	}
	args := []string{"split-window", flag, "-t", ref.Name}
	if strings.TrimSpace(cwd) != "" {
		args = append(args, "-c", strings.TrimSpace(cwd))
	}
	if len(cmd) > 0 {
		args = append(args, joinShellQuoted(cmd))
	}
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, args...); err != nil {
		return fmt.Errorf("split-window in %s: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// ValidPaneID reports whether id is a tmux pane id such as "%12". Anything else (a session
// name, "{last}", a window target) would let a pane route act on a different target.
func ValidPaneID(id string) bool {
	if len(id) < 2 || len(id) > 12 || id[0] != '%' {
		return false
	}
	for _, r := range id[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (c *Client) SelectPane(ctx context.Context, ref SessionRef, paneID string) error {
	ref = ref.Normalized()
	if !ValidPaneID(paneID) {
		return fmt.Errorf("invalid pane id %q", paneID)
	}
	// Select the containing window first so focusing a pane in an inactive window brings it into view.
	_, _, _ = c.Runner.Run(ctx, ref.Host, nil, "select-window", "-t", paneID)
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "select-pane", "-t", paneID); err != nil {
		return fmt.Errorf("select-pane %s: %w (%s)", paneID, err, strings.TrimSpace(stderr))
	}
	return nil
}

func (c *Client) KillPane(ctx context.Context, ref SessionRef, paneID string) error {
	ref = ref.Normalized()
	if !ValidPaneID(paneID) {
		return fmt.Errorf("invalid pane id %q", paneID)
	}
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "kill-pane", "-t", paneID); err != nil {
		return fmt.Errorf("kill-pane %s: %w (%s)", paneID, err, strings.TrimSpace(stderr))
	}
	return nil
}

// HasSession reports whether a session with exactly this name exists, using a
// single cheap `tmux has-session` call (no pane listing, captures, or git probes).
func (c *Client) HasSession(ctx context.Context, ref SessionRef) error {
	ref = ref.Normalized()
	// "=" forces an exact name match instead of tmux's default prefix matching.
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "has-session", "-t", "="+ref.Name); err != nil {
		return fmt.Errorf("session %q not found: %w (%s)", ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// CachedScreen returns the plain-text capture taken while listing sessions, if it is
// still current for the session's active pane, activity timestamp, and dead flag.
// It never runs tmux, so callers can fall back to CapturePane on a miss.
func (c *Client) CachedScreen(s Session) (string, bool) {
	c.screenMu.Lock()
	defer c.screenMu.Unlock()
	ce, ok := c.screenCache[s.Host+"\x00"+s.Name]
	if !ok || !ce.validFor(s) {
		return "", false
	}
	return ce.screen, true
}

// ScreenCaptureLines is the scrollback depth captured for each session during listing.
const ScreenCaptureLines = 60

// CapturePane reads recent lines from the session's active pane.
func (c *Client) CapturePane(ctx context.Context, ref SessionRef, lines int, ansi bool) (string, error) {
	ref = ref.Normalized()
	return c.captureTarget(ctx, ref.Host, ref.Name, lines, ansi)
}

func (c *Client) captureTarget(ctx context.Context, host, target string, lines int, ansi bool) (string, error) {
	if lines <= 0 {
		lines = 100
	}
	args := []string{"capture-pane", "-t", target, "-p", "-J", "-S", fmt.Sprintf("-%d", lines)}
	if ansi {
		args = append(args, "-e")
	}
	stdout, stderr, err := c.Runner.Run(ctx, host, nil, args...)
	if err != nil {
		return "", fmt.Errorf("capture %s: %w (%s)", target, err, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

// SendText safely injects arbitrary (even multi-line) text via tmux load-buffer + paste-buffer.
func (c *Client) SendText(ctx context.Context, ref SessionRef, text string, pressEnter bool) error {
	ref = ref.Normalized()
	if text != "" {
		bufName := "ntmux-" + randomHex(4)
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
	// "--" keeps a key that starts with "-" from being read as a send-keys flag.
	args := append([]string{"send-keys", "-t", ref.Name, "--"}, keys...)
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
	_, _, _ = c.Runner.Run(ctx, ref.Host, nil, "set-environment", "-t", clean, "NTMUX_SESSION", newRef.String())
	if c.Meta != nil {
		_ = c.Meta.RenameSession(ref.String(), newRef.String())
	}
	return c.GetSession(ctx, newRef)
}

// SetOption sets a tmux session user option.
func (c *Client) SetOption(ctx context.Context, ref SessionRef, key, value string) error {
	ref = ref.Normalized()
	if _, stderr, err := c.Runner.Run(ctx, ref.Host, nil, "set-option", "-t", ref.Name, key, value); err != nil {
		return fmt.Errorf("set-option %s on %s: %w (%s)", key, ref.String(), err, strings.TrimSpace(stderr))
	}
	return nil
}

// SetStatus records an explicit status hook on a session.
func (c *Client) SetStatus(ctx context.Context, ref SessionRef, status Status) error {
	if err := c.SetOption(ctx, ref, "@ntmux_status", string(status)); err != nil {
		return err
	}
	return c.SetOption(ctx, ref, "@ntmux_status_ts", strconv.FormatInt(c.Now().Unix(), 10))
}

// SetPinned pins or unpins a session via @ntmux_pinned.
func (c *Client) SetPinned(ctx context.Context, ref SessionRef, pinned bool) error {
	val := "0"
	if pinned {
		val = "1"
	}
	return c.SetOption(ctx, ref, "@ntmux_pinned", val)
}

// SetNote sets or clears the @ntmux_note user option on a session.
func (c *Client) SetNote(ctx context.Context, ref SessionRef, note string) error {
	return c.SetOption(ctx, ref, "@ntmux_note", strings.TrimSpace(note))
}

// SetProject sets or clears the @ntmux_project user option on a live session.
func (c *Client) SetProject(ctx context.Context, ref SessionRef, project string) error {
	ref = ref.Normalized()
	return c.SetOption(ctx, ref, "@ntmux_project", strings.TrimSpace(project))
}

// SetTags replaces the @ntmux_tags user option on a live session.
func (c *Client) SetTags(ctx context.Context, ref SessionRef, tags []string) ([]string, error) {
	ref = ref.Normalized()
	clean := meta.NormalizeTags(tags)
	if err := c.SetOption(ctx, ref, "@ntmux_tags", strings.Join(clean, ",")); err != nil {
		return nil, err
	}
	return clean, nil
}

// AddTags appends tags to a live session's @ntmux_tags option.
func (c *Client) AddTags(ctx context.Context, ref SessionRef, tags []string) ([]string, error) {
	ref = ref.Normalized()
	sess, err := c.GetSession(ctx, ref)
	if err != nil {
		return nil, err
	}
	merged := meta.NormalizeTags(append(append([]string{}, sess.Tags...), tags...))
	if err := c.SetOption(ctx, ref, "@ntmux_tags", strings.Join(merged, ",")); err != nil {
		return nil, err
	}
	return merged, nil
}

// RemoveTags removes tags from a live session's @ntmux_tags option.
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
	if err := c.SetOption(ctx, ref, "@ntmux_tags", strings.Join(kept, ",")); err != nil {
		return nil, err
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

type gitCacheEntry struct {
	branch   string
	topLevel string
	at       time.Time
}

var (
	gitCacheMu sync.Mutex
	gitCache   = map[string]gitCacheEntry{}
)

func detectGitInfo(dir string) (branch string, topLevel string) {
	gitCacheMu.Lock()
	if e, ok := gitCache[dir]; ok && time.Since(e.at) < 30*time.Second {
		gitCacheMu.Unlock()
		return e.branch, e.topLevel
	}
	gitCacheMu.Unlock()

	// Fast path: walk up parent directories to read .git/HEAD directly (zero subprocess forks).
	// Falls back to `git rev-parse` only for git worktrees/submodules where .git is a file.
	if b, root, ok := detectGitInfoFast(dir); ok {
		branch, topLevel = b, root
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD", "--show-toplevel")
		out, err := cmd.Output()
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) >= 1 {
				branch = strings.TrimSpace(lines[0])
			}
			if len(lines) >= 2 {
				topLevel = strings.TrimSpace(lines[1])
			}
		}
	}

	gitCacheMu.Lock()
	if len(gitCache) > 256 {
		gitCache = map[string]gitCacheEntry{}
	}
	gitCache[dir] = gitCacheEntry{branch: branch, topLevel: topLevel, at: time.Now()}
	gitCacheMu.Unlock()
	return branch, topLevel
}

func detectGitInfoFast(dir string) (branch string, topLevel string, handled bool) {
	cur := filepath.Clean(dir)
	for {
		dotGit := filepath.Join(cur, ".git")
		fi, err := os.Stat(dotGit)
		if err == nil {
			if !fi.IsDir() {
				// Worktree or submodule (.git file) -> let git rev-parse handle it.
				return "", "", false
			}
			raw, err := os.ReadFile(filepath.Join(dotGit, "HEAD"))
			if err != nil {
				return "", cur, true
			}
			head := strings.TrimSpace(string(raw))
			if strings.HasPrefix(head, "ref: refs/heads/") {
				return strings.TrimPrefix(head, "ref: refs/heads/"), cur, true
			}
			if strings.HasPrefix(head, "ref: ") {
				return filepath.Base(strings.TrimPrefix(head, "ref: ")), cur, true
			}
			if len(head) >= 7 {
				return head[:7], cur, true
			}
			return "HEAD", cur, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", true
		}
		cur = parent
	}
}
