package omni

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureWorkspaceCreatesCanonicalAndSymlinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "omni")
	outDir, err := EnsureWorkspace(dir, "http://127.0.0.1:7682")
	if err != nil || outDir != dir {
		t.Fatalf("EnsureWorkspace failed: dir=%q err=%v", outDir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "INSTRUCTIONS.md")); err != nil {
		t.Fatalf("missing INSTRUCTIONS.md: %v", err)
	}
	for _, link := range []string{"CLAUDE.md", "AGENTS.md", "GEMINI.md"} {
		target, err := os.Readlink(filepath.Join(dir, link))
		if err != nil || target != "INSTRUCTIONS.md" {
			t.Fatalf("expected %s -> INSTRUCTIONS.md, got %q (err=%v)", link, target, err)
		}
	}
}
