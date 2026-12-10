package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Preset defines a named launch template (e.g. claude, codex, agy, shell).
type Preset struct {
	Cmd         []string          `toml:"cmd" json:"cmd"`
	Description string            `toml:"description" json:"description,omitempty"`
	Env         map[string]string `toml:"env" json:"env,omitempty"`
}

// HostConfig configures a remote machine accessed over SSH + tmux (no remote daemon needed).
type HostConfig struct {
	SSHTarget  string   `toml:"ssh_target" json:"ssh_target"`
	Socket     string   `toml:"socket" json:"socket,omitempty"`
	DefaultDir string   `toml:"default_dir" json:"default_dir,omitempty"`
	SSHArgs    []string `toml:"ssh_args" json:"ssh_args,omitempty"`
}

// CompilerConfig defines how a source file extension (e.g. "tex", "typ", "dot") is compiled
// into a previewable output (e.g. ".pdf", ".svg") or checked via stdout/stderr.
// Supported placeholders in Cmd args: {file}, {path}, {stem}, {dir}, {output}.
type CompilerConfig struct {
	Cmd        []string `toml:"cmd" json:"cmd"`
	OutputExt  string   `toml:"output_ext" json:"output_ext,omitempty"`
	TimeoutSec int      `toml:"timeout_sec" json:"timeout_sec,omitempty"`
}

// UIConfig sets server-wide Web UI defaults. Individual browsers can still override
// any setting locally via the Customize (⚙) popover.
type UIConfig struct {
	Theme              string `toml:"theme" json:"theme"`
	FontSize           int    `toml:"font_size" json:"font_size"`
	SortBy             string `toml:"sort_by" json:"sort_by"`
	GroupBy            string `toml:"group_by" json:"group_by"`
	ConfirmDestructive bool   `toml:"confirm_destructive" json:"confirm_destructive"`
	WarnOnClose        bool   `toml:"warn_on_close" json:"warn_on_close"`
	AutoCompile        bool   `toml:"auto_compile" json:"auto_compile"`
	Composer           bool   `toml:"composer" json:"composer"`
	TmuxButtons        bool   `toml:"tmux_buttons" json:"tmux_buttons"`
	MetaButtons        bool   `toml:"meta_buttons" json:"meta_buttons"`
	UtilButtons        bool   `toml:"util_buttons" json:"util_buttons"`
	QuickKeys          bool   `toml:"quick_keys" json:"quick_keys"`
	StatusCounts       bool   `toml:"status_counts" json:"status_counts"`
	Dashboard          bool   `toml:"dashboard" json:"dashboard"`
	SidebarControls    bool   `toml:"sidebar_controls" json:"sidebar_controls"`
}

// Config holds the runtime configuration for ntmux.
type Config struct {
	Socket         string                    `toml:"socket" json:"socket"`
	Listen         string                    `toml:"listen" json:"listen"`
	Token          string                    `toml:"token" json:"-"`
	TokenWarning   string                    `toml:"-" json:"-"` // set by Load when other accounts can read the token's config file
	TLSCert        string                    `toml:"tls_cert" json:"-"`
	TLSKey         string                    `toml:"tls_key" json:"-"`
	TrustProxy     bool                      `toml:"trust_proxy" json:"-"`
	AllowedOrigins []string                  `toml:"allowed_origins" json:"-"`
	AllowedHosts   []string                  `toml:"allowed_hosts" json:"-"`
	TmuxConf       string                    `toml:"tmux_conf" json:"tmux_conf"`
	UI             UIConfig                  `toml:"ui" json:"ui"`
	Presets        map[string]Preset         `toml:"presets" json:"presets"`
	Hosts          map[string]HostConfig     `toml:"hosts" json:"hosts"`
	StrictHosts    bool                      `toml:"strict_hosts" json:"-"`
	Compilers      map[string]CompilerConfig `toml:"compilers" json:"compilers"`

	// AllowOtherLocalUsers turns off the same-account check that protects a token-less
	// loopback server from other accounts on the same machine.
	AllowOtherLocalUsers bool `toml:"allow_other_local_users" json:"-"`
}

// DefaultConfigDir returns ~/.config/ntmux (respecting XDG_CONFIG_HOME).
func DefaultConfigDir() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "ntmux")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ntmux"
	}
	return filepath.Join(home, ".config", "ntmux")
}

// DefaultConfigPath returns ~/.config/ntmux/config.toml.
func DefaultConfigPath() string {
	return filepath.Join(DefaultConfigDir(), "config.toml")
}

// Default returns a ready-to-use configuration with sensible built-in presets.
// TmuxConf is intentionally empty by default so native tmux loads the user's own ~/.tmux.conf.
func Default() *Config {
	return &Config{
		Socket: "default",
		Listen: "127.0.0.1:7682",
		UI: UIConfig{
			Theme:              "gruvbox-dark",
			FontSize:           13,
			SortBy:             "name",
			GroupBy:            "flat",
			ConfirmDestructive: true,
		},
		Presets: map[string]Preset{
			"claude": {
				Cmd:         []string{"claude"},
				Description: "Claude Code interactive agent",
			},
			"codex": {
				Cmd:         []string{"codex"},
				Description: "OpenAI Codex CLI agent",
			},
			"agy": {
				Cmd:         []string{"agy"},
				Description: "Antigravity CLI agent",
			},
			"shell": {
				Cmd:         nil,
				Description: "Plain login shell",
			},
		},
		Hosts: map[string]HostConfig{},
		Compilers: map[string]CompilerConfig{
			"tex": {
				Cmd:        []string{"latexmk", "-norc", "-pdf", "-interaction=nonstopmode", "-halt-on-error", "-no-shell-escape", "{file}"},
				OutputExt:  ".pdf",
				TimeoutSec: 30,
			},
			"typ": {
				Cmd:        []string{"typst", "compile", "{file}", "{output}"},
				OutputExt:  ".pdf",
				TimeoutSec: 30,
			},
			"dot": {
				Cmd:        []string{"dot", "-Tsvg", "{file}", "-o", "{output}"},
				OutputExt:  ".svg",
				TimeoutSec: 15,
			},
		},
	}
}

// NormalizeCompilerExt normalizes an extension key (e.g. ".TEX" or "tex" -> "tex").
func NormalizeCompilerExt(ext string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
}

// CompilerFor looks up a configured compiler for a file extension (with or without leading dot).
func (c *Config) CompilerFor(ext string) (CompilerConfig, bool) {
	if c == nil || c.Compilers == nil {
		return CompilerConfig{}, false
	}
	cc, ok := c.Compilers[NormalizeCompilerExt(ext)]
	if !ok || len(cc.Cmd) == 0 {
		return CompilerConfig{}, false
	}
	return cc, true
}

// Load reads config from path (or DefaultConfigPath if empty), merging defaults and env vars.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path == "" {
		if envPath := os.Getenv("NTMUX_CONFIG"); envPath != "" {
			path = envPath
		} else {
			path = DefaultConfigPath()
		}
	}

	if data, err := os.ReadFile(path); err == nil {
		// Pre-seed UI with defaults so toml.Decode only overwrites keys present in the file.
		fileCfg := Config{UI: cfg.UI}
		if _, err := toml.Decode(string(data), &fileCfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		if fileCfg.Socket != "" {
			cfg.Socket = fileCfg.Socket
		}
		if fileCfg.Listen != "" {
			cfg.Listen = fileCfg.Listen
		}
		if fileCfg.Token != "" {
			cfg.Token = fileCfg.Token
			// Remember when other accounts on this machine can read the file that holds the token.
			if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
				cfg.TokenWarning = fmt.Sprintf("%s holds the auth token but is readable by other users (mode %04o); run: chmod 600 %s", path, fi.Mode().Perm(), path)
			}
		}
		if fileCfg.TLSCert != "" {
			cfg.TLSCert = expandHome(fileCfg.TLSCert)
		}
		if fileCfg.TLSKey != "" {
			cfg.TLSKey = expandHome(fileCfg.TLSKey)
		}
		if fileCfg.TrustProxy {
			cfg.TrustProxy = true
		}
		if fileCfg.AllowOtherLocalUsers {
			cfg.AllowOtherLocalUsers = true
		}
		if len(fileCfg.AllowedOrigins) > 0 {
			cfg.AllowedOrigins = fileCfg.AllowedOrigins
		}
		if len(fileCfg.AllowedHosts) > 0 {
			cfg.AllowedHosts = fileCfg.AllowedHosts
		}
		if fileCfg.TmuxConf != "" {
			cfg.TmuxConf = expandHome(fileCfg.TmuxConf)
		}
		if fileCfg.UI.FontSize < 9 || fileCfg.UI.FontSize > 28 {
			fileCfg.UI.FontSize = cfg.UI.FontSize
		}
		if fileCfg.UI.Theme == "" {
			fileCfg.UI.Theme = cfg.UI.Theme
		}
		if fileCfg.UI.SortBy == "" {
			fileCfg.UI.SortBy = cfg.UI.SortBy
		}
		if fileCfg.UI.GroupBy == "" {
			fileCfg.UI.GroupBy = cfg.UI.GroupBy
		}
		cfg.UI = fileCfg.UI
		for k, v := range fileCfg.Presets {
			cfg.Presets[k] = v
		}
		for k, v := range fileCfg.Hosts {
			if v.SSHTarget == "" {
				v.SSHTarget = k
			}
			cfg.Hosts[k] = v
		}
		if fileCfg.StrictHosts {
			cfg.StrictHosts = true
		}
		for k, v := range fileCfg.Compilers {
			key := NormalizeCompilerExt(k)
			if len(v.Cmd) == 0 {
				delete(cfg.Compilers, key)
				continue
			}
			if v.OutputExt != "" && !strings.HasPrefix(v.OutputExt, ".") {
				v.OutputExt = "." + strings.ToLower(v.OutputExt)
			}
			cfg.Compilers[key] = v
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	// Environment variable overrides
	if v := os.Getenv("NTMUX_SOCKET"); v != "" {
		cfg.Socket = v
	}
	if v := os.Getenv("NTMUX_LISTEN"); v != "" {
		cfg.Listen = v
	}
	if v := os.Getenv("NTMUX_TOKEN"); v != "" {
		cfg.Token = v
		cfg.TokenWarning = ""
	}
	if v := os.Getenv("NTMUX_TLS_CERT"); v != "" {
		cfg.TLSCert = expandHome(v)
	}
	if v := os.Getenv("NTMUX_TLS_KEY"); v != "" {
		cfg.TLSKey = expandHome(v)
	}
	if v := os.Getenv("NTMUX_TRUST_PROXY"); v == "1" || v == "true" {
		cfg.TrustProxy = true
	}

	return cfg, nil
}

// ResolveHost returns the HostConfig for a given host name.
// If not explicitly configured, it treats the name itself as an SSH target (zero-config SSH!).
func (c *Config) ResolveHost(host string) HostConfig {
	if hc, ok := c.Hosts[host]; ok {
		if hc.SSHTarget == "" {
			hc.SSHTarget = host
		}
		if hc.Socket == "" {
			hc.Socket = c.Socket
		}
		return hc
	}
	return HostConfig{
		SSHTarget: host,
		Socket:    c.Socket,
	}
}

// HostNames returns sorted configured remote host names.
func (c *Config) HostNames() []string {
	names := make([]string, 0, len(c.Hosts))
	for k := range c.Hosts {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// PresetNames returns sorted preset names.
func (c *Config) PresetNames() []string {
	names := make([]string, 0, len(c.Presets))
	for k := range c.Presets {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// SampleTOML returns a commented starter config.toml.
func SampleTOML() string {
	return `# ntmux configuration (~/.config/ntmux/config.toml)
# ntmux is Not tmux (actually, it is tmux).
# Everything works out of the box with zero config on your normal tmux server.

socket = "default"
listen = "127.0.0.1:7682"
# token = "optional-secret-for-http-api"
# Without a token, requests are only accepted when the browser addresses the
# server by IP address or "localhost" (this blocks DNS rebinding). List any
# other host name you use to reach it, for example a LAN name:
# allowed_hosts = ["devbox.lan"]
# Without a token, ntmux on Linux only answers loopback connections made by your
# own account (and root), so other people on a shared machine cannot drive your
# shells. A reverse proxy or tunnel that runs as a different account is refused
# too: give it a token instead, or turn the check off here:
# allow_other_local_users = true

# By default any "name@host" is tried as an ssh destination (zero-config SSH).
# Set this to only allow the hosts listed under [hosts]:
# strict_hosts = true

[presets.shell]
cmd = []
description = "Plain login shell"

[presets.claude]
cmd = ["claude"]
description = "Claude Code interactive agent"

[presets.codex]
cmd = ["codex"]
description = "OpenAI Codex CLI agent"

[presets.agy]
cmd = ["agy"]
description = "Antigravity CLI agent"

# Web UI defaults (individual browsers can still override locally via ⚙).
# [ui]
# theme = "gruvbox-dark"
# font_size = 13
# sort_by = "name"          # name | recent | status | created
# group_by = "flat"           # flat | project
# confirm_destructive = true  # prompt before Kill, Respawn, or closing windows/panes
# warn_on_close = false       # warn before closing the browser tab while a terminal is open
# auto_compile = false        # auto-compile .tex/.typ/.dot on save in Preview
# composer = false          # prompt composer dock below terminal
# tmux_buttons = false      # +Win, Pane ⬌, Pane ⬍ in terminal bar
# meta_buttons = false      # Pin Dir, Tags, Project, Note, Rename in terminal bar
# util_buttons = false      # Log, Copy CLI, Restart, Kill in terminal bar
# quick_keys = false        # Ctrl-C, Esc, y↵ touch buttons
# status_counts = false     # header status count pills
# dashboard = false         # Dashboard tab in header
# sidebar_controls = false  # sidebar group & sort dropdowns

# Preview compilers (built-in defaults: tex -> .pdf, typ -> .pdf, dot -> .svg).
# Placeholders: {file}, {path}, {stem}, {dir}, {output}. Set cmd = [] to disable.
#
# [compilers.tex]
# cmd = ["latexmk", "-norc", "-pdf", "-interaction=nonstopmode", "-halt-on-error", "-no-shell-escape", "{file}"]
# output_ext = ".pdf"
# timeout_sec = 30

# Add remote SSH hosts here (zero daemon needed on remote — just ssh + tmux).
#
# [hosts.frodo]
# ssh_target = "192.168.0.204"
# socket = "default"
# default_dir = "~"
`
}

func expandHome(p string) string {
	if len(p) >= 2 && p[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// ReadTokenFile reads an auth token from the first non-empty line of path. The second result is
// a warning to show the user when the file can be read by other accounts.
func ReadTokenFile(path string) (token, warning string, err error) {
	path = expandHome(path)
	fi, err := os.Stat(path)
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			token = line
			break
		}
	}
	if token == "" {
		return "", "", fmt.Errorf("%s contains no token", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		warning = fmt.Sprintf("%s holds the auth token but is readable by other users (mode %04o); run: chmod 600 %s", path, fi.Mode().Perm(), path)
	}
	return token, warning, nil
}
