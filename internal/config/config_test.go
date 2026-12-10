package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := Default()
	if cfg.Socket != "default" {
		t.Fatalf("expected default socket 'default', got %q", cfg.Socket)
	}
	if !cfg.UI.ConfirmDestructive {
		t.Fatal("expected ConfirmDestructive to default to true")
	}
	if cfg.UI.WarnOnClose {
		t.Fatal("expected WarnOnClose to default to false")
	}
	if !strings.Contains(SampleTOML(), "# warn_on_close = false") {
		t.Fatal("expected SampleTOML to document warn_on_close = false")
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
confirm_destructive = false
warn_on_close = true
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
	if cfg.UI.ConfirmDestructive || !cfg.UI.WarnOnClose || !cfg.UI.AutoCompile || !cfg.UI.Composer || !cfg.UI.TmuxButtons || cfg.UI.QuickKeys {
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

func TestTokenFileAndPermissionWarnings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NTMUX_TOKEN", "")

	tokPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokPath, []byte("\n  s3cr3t-token-value-0123456789  \nignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, warn, err := ReadTokenFile(tokPath)
	if err != nil || tok != "s3cr3t-token-value-0123456789" || warn != "" {
		t.Fatalf("ReadTokenFile = %q, %q, %v", tok, warn, err)
	}
	if err := os.Chmod(tokPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, warn, _ := ReadTokenFile(tokPath); warn == "" {
		t.Fatal("expected a warning for a world-readable token file")
	}
	empty := filepath.Join(dir, "empty")
	_ = os.WriteFile(empty, []byte("\n\n"), 0o600)
	if _, _, err := ReadTokenFile(empty); err == nil {
		t.Fatal("expected an error for an empty token file")
	}

	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte("token = \"abc\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TokenWarning == "" {
		t.Fatal("expected a warning for a token in a world-readable config file")
	}
	if err := os.Chmod(cfgPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = Load(cfgPath); cfg.TokenWarning != "" {
		t.Fatalf("unexpected warning for a 0600 config: %s", cfg.TokenWarning)
	}
}
