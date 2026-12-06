package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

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

// Config holds the runtime configuration for cac.
type Config struct {
	Socket   string                `toml:"socket" json:"socket"`
	Listen   string                `toml:"listen" json:"listen"`
	Token    string                `toml:"token" json:"-"`
	TmuxConf string                `toml:"tmux_conf" json:"tmux_conf"`
	Presets  map[string]Preset     `toml:"presets" json:"presets"`
	Hosts    map[string]HostConfig `toml:"hosts" json:"hosts"`
}

// DefaultConfigDir returns ~/.config/cac (respecting XDG_CONFIG_HOME).
func DefaultConfigDir() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "cac")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".cac"
	}
	return filepath.Join(home, ".config", "cac")
}

// DefaultConfigPath returns ~/.config/cac/config.toml.
func DefaultConfigPath() string {
	return filepath.Join(DefaultConfigDir(), "config.toml")
}

// Default returns a ready-to-use configuration with sensible built-in presets.
func Default() *Config {
	dir := DefaultConfigDir()
	return &Config{
		Socket:   "cac",
		Listen:   "127.0.0.1:7681",
		TmuxConf: filepath.Join(dir, "tmux.conf"),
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
	}
}

// Load reads config from path (or DefaultConfigPath if empty), merging defaults and env vars.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path == "" {
		if envPath := os.Getenv("CAC_CONFIG"); envPath != "" {
			path = envPath
		} else {
			path = DefaultConfigPath()
		}
	}

	if data, err := os.ReadFile(path); err == nil {
		var fileCfg Config
		if err := toml.Unmarshal(data, &fileCfg); err != nil {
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
		}
		if fileCfg.TmuxConf != "" {
			cfg.TmuxConf = expandHome(fileCfg.TmuxConf)
		}
		for k, v := range fileCfg.Presets {
			cfg.Presets[k] = v
		}
		for k, v := range fileCfg.Hosts {
			if v.SSHTarget == "" {
				v.SSHTarget = k
			}
			cfg.Hosts[k] = v
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	// Environment variable overrides
	if v := os.Getenv("CAC_SOCKET"); v != "" {
		cfg.Socket = v
	}
	if v := os.Getenv("CAC_LISTEN"); v != "" {
		cfg.Listen = v
	}
	if v := os.Getenv("CAC_TOKEN"); v != "" {
		cfg.Token = v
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
	return `# cac configuration (~/.config/cac/config.toml)
# Everything works out of the box with zero config; customize as needed.

socket = "cac"
listen = "127.0.0.1:7681"
# token = "optional-secret-for-http-api"

[presets.claude]
cmd = ["claude"]
description = "Claude Code interactive agent"

[presets.codex]
cmd = ["codex"]
description = "OpenAI Codex CLI agent"

[presets.agy]
cmd = ["agy"]
description = "Antigravity CLI agent"

[presets.shell]
cmd = []
description = "Plain login shell"

# Add remote SSH hosts here (zero daemon needed on remote — just ssh + tmux).
# Tip: enable SSH ControlMaster in ~/.ssh/config for instant (~30ms) commands.
#
# [hosts.workstation]
# ssh_target = "workstation"
# socket = "cac"
# default_dir = "~/github"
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
