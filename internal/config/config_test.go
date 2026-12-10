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

func TestLoadUIAndCompilersConfig(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config.toml")
	content := `
[ui]
theme = "nord"
font_size = 15
sort_by = "recent"
group_by = "project"
auto_compile = true
composer = true
tmux_buttons = true

[compilers.tex]
cmd = ["xelatex", "-interaction=nonstopmode", "-no-shell-escape", "{file}"]
output_ext = "pdf"
timeout_sec = 45

[compilers.dot]
cmd = []

[compilers.c]
cmd = ["cc", "-Wall", "-fsyntax-only", "{file}"]
`
	if err := os.WriteFile(cfgFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgFile)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.UI.Theme != "nord" || cfg.UI.FontSize != 15 || cfg.UI.SortBy != "recent" || cfg.UI.GroupBy != "project" {
		t.Fatalf("unexpected UI config: %+v", cfg.UI)
	}
	if !cfg.UI.AutoCompile || !cfg.UI.Composer || !cfg.UI.TmuxButtons || cfg.UI.QuickKeys {
		t.Fatalf("unexpected UI toggles: %+v", cfg.UI)
	}
	tex, ok := cfg.CompilerFor(".TEX")
	if !ok || tex.Cmd[0] != "xelatex" || tex.OutputExt != ".pdf" || tex.TimeoutSec != 45 {
		t.Fatalf("unexpected tex compiler: ok=%v %+v", ok, tex)
	}
	if _, ok := cfg.CompilerFor(".dot"); ok {
		t.Fatal("expected dot compiler to be disabled when cmd = []")
	}
	if _, ok := cfg.CompilerFor(".typ"); !ok {
		t.Fatal("expected built-in typ compiler to remain merged")
	}
	if cComp, ok := cfg.CompilerFor("c"); !ok || cComp.Cmd[0] != "cc" {
		t.Fatalf("expected custom c compiler, got ok=%v %+v", ok, cComp)
	}
}
