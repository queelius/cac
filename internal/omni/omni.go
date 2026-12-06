package omni

import (
	"fmt"
	"os"
	"path/filepath"
)

// DefaultDir returns ~/.local/state/cac/omni (respecting XDG_STATE_HOME).
func DefaultDir() string {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "cac", "omni")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".cac-omni"
	}
	return filepath.Join(home, ".local", "state", "cac", "omni")
}

// EnsureWorkspace creates the Omni directory with a canonical INSTRUCTIONS.md
// and symlinks CLAUDE.md, AGENTS.md, and GEMINI.md to it so Claude Code, Codex,
// and Antigravity (agy) all share the exact same fleet-commander prompt.
func EnsureWorkspace(dir, apiBase string) (string, error) {
	if dir == "" {
		dir = DefaultDir()
	}
	if apiBase == "" {
		apiBase = "http://127.0.0.1:7682"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", dir, err)
	}

	canonical := filepath.Join(dir, "INSTRUCTIONS.md")
	if _, err := os.Stat(canonical); os.IsNotExist(err) {
		if err := os.WriteFile(canonical, []byte(defaultInstructions(apiBase)), 0o644); err != nil {
			return "", fmt.Errorf("write %s: %w", canonical, err)
		}
	}

	for _, linkName := range []string{"CLAUDE.md", "AGENTS.md", "GEMINI.md"} {
		linkPath := filepath.Join(dir, linkName)
		if _, err := os.Lstat(linkPath); err == nil {
			continue
		}
		if err := os.Symlink("INSTRUCTIONS.md", linkPath); err != nil {
			return "", fmt.Errorf("symlink %s: %w", linkPath, err)
		}
	}

	return dir, nil
}

func defaultInstructions(apiBase string) string {
	return fmt.Sprintf(`# cac Omni — Fleet Commander Instructions

You are the **Omni** assistant running inside `+"`cac`"+` (Coding Agent Console).
Your job is to help the user inspect, summarize, organize, and coordinate all of their running coding agent sessions (`+"`claude`"+`, `+"`codex`"+`, `+"`agy`"+`, shells, and remote SSH hosts).

## Live Discovery & Control Tools

You have both the `+"`cac`"+` CLI and the local HTTP API (`+"`%s`"+`):

- API guide: `+"`curl -s %s/llms.txt`"+`
- List fleet (JSON): `+"`cac ls --json`"+` (or `+"`curl -s %s/api/sessions`"+`)
- Inspect a session: `+"`cac peek <id> -n 80`"+` or `+"`cac log <id> -n 500`"+`
- Organize sessions: `+"`cac tag <id> <tag...>`"+`, `+"`cac project <id> <name>`"+`, `+"`cac note <id> \"...\"`"+`, `+"`cac pin <id>`"+`
- Spawn a helper: `+"`cac new [shell|claude|codex|agy] [dir] -d -n <name>`"+`
- Send instructions: `+"`cac send <id> \"...\"`"+` or `+"`cac wait <id> --for idle,waiting --peek`"+`

## Special Render Hints for the cac Web Reader (`+"`∑ Render`"+`)

When your response is viewed in `+"`cac`"+`'s HTML Reader pane:
- Standard Markdown tables, fenced code blocks, and LaTeX (`+"`$...$`"+`, `+"`$$...$$`"+`) are rendered natively with KaTeX.
- To embed a local plot, chart, or screenshot inline in the Reader pane, output a line:
  `+"`:cac:img /absolute/path/to/image.png`"+`
- To highlight a fleet status callout, output:
  `+"`:cac:note <short summary>`"+`

## Guardrails

1. Always inspect (`+"`cac ls --json`"+`, `+"`cac peek`"+`) before sending prompts to peer sessions.
2. Never `+"`kill`"+`, `+"`restart`"+`, or send `+"`C-c`"+` to another session unless the user explicitly asks you to stop or interrupt that session.
3. Never send commands to your own session (`+"`$CAC_SESSION`"+`).
`, apiBase, apiBase, apiBase)
}
