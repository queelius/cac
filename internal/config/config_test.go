package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := Default()
	if cfg.Socket != "default" {
		t.Fatalf("expected default socket 'default', got %q", cfg.Socket)
	}
	for _, preset := range []string{"claude", "codex", "agy", "shell"} {
		if _, ok := cfg.Presets[preset]; !ok {
			t.Fatalf("missing default preset %q", preset)
		}
	}
}

func TestLoadMergesTOMLAndEnv(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config.toml")
	content := `
socket = "my-ntmux"
listen = "127.0.0.1:9999"

[presets.aider]
cmd = ["aider"]
description = "Aider pair programmer"

[hosts.gpu01]
ssh_target = "alex@gpu01"
default_dir = "/work"
`
	if err := os.WriteFile(cfgFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NTMUX_TOKEN", "secret123")
	cfg, err := Load(cfgFile)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Socket != "my-ntmux" {
		t.Fatalf("got socket %q", cfg.Socket)
	}
	if cfg.Listen != "127.0.0.1:9999" {
		t.Fatalf("got listen %q", cfg.Listen)
	}
	if cfg.Token != "secret123" {
		t.Fatalf("expected env token override, got %q", cfg.Token)
	}
	if _, ok := cfg.Presets["aider"]; !ok {
		t.Fatal("expected custom preset aider")
	}
	if _, ok := cfg.Presets["claude"]; !ok {
		t.Fatal("expected built-in preset claude to remain merged")
	}

	hc := cfg.ResolveHost("gpu01")
	if hc.SSHTarget != "alex@gpu01" || hc.Socket != "my-ntmux" || hc.DefaultDir != "/work" {
		t.Fatalf("unexpected resolved host: %+v", hc)
	}

	// Zero-config ad-hoc SSH host fallback
	adhoc := cfg.ResolveHost("box.example.com")
	if adhoc.SSHTarget != "box.example.com" || adhoc.Socket != "my-ntmux" {
		t.Fatalf("unexpected adhoc host: %+v", adhoc)
	}
}
