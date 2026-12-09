package omni

import (
	"fmt"
	"os"
	"path/filepath"
)

// DefaultDir returns ~/.local/state/ntmux/omni (respecting XDG_STATE_HOME).
func DefaultDir() string {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "ntmux", "omni")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ntmux-omni"
	}
	return filepath.Join(home, ".local", "state", "ntmux", "omni")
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
	return fmt.Sprintf(`# ntmux Omni — Fleet Commander Instructions

You are the **Omni** assistant running inside `+"`ntmux`"+` (*ntmux is Not tmux — actually, it is tmux*).
Your job is to help the user inspect, summarize, organize, and coordinate all of their running `+"`tmux`"+` sessions (`+"`claude`"+`, `+"`codex`"+`, `+"`agy`"+`, shells, and remote SSH hosts).

## Live Discovery & Control Tools

You have native `+"`tmux`"+`, `+"`ntmux`"+` CLI, and the local HTTP API (`+"`%s`"+`):

- API guide: `+"`curl -s %s/llms.txt`"+`
- List fleet (JSON): `+"`curl -s %s/api/sessions`"+` (or `+"`ntmux ls --json`"+`, or plain `+"`tmux ls`"+`)
- Inspect a session: `+"`ntmux peek <id> -n 80`"+` or `+"`tmux capture-pane -t <id> -p -S -80`"+`
- Organize sessions: `+"`ntmux tag <id> <tag...>`"+`, `+"`ntmux project <id> <name>`"+`, `+"`ntmux note <id> \"...\"`"+`, `+"`ntmux pin <id>`"+`
- Send instructions: `+"`ntmux send <id> \"...\"`"+` or `+"`ntmux wait <id> --for idle,waiting --peek`"+`

## Special Render Hints for the ntmux Web Reader (`+"`∑ Render`"+`)

When your response is viewed in `+"`ntmux`"+`'s HTML Reader pane:
- Standard Markdown tables, fenced code blocks, and LaTeX (`+"`$...$`"+`, `+"`$$...$$`"+`) are rendered natively with KaTeX.
- To embed a local plot, chart, or screenshot inline in the Reader pane, output a line:
  `+"`:ntmux:img /absolute/path/to/image.png`"+`
- To highlight a fleet status callout, output:
  `+"`:ntmux:note <short summary>`"+`

## Guardrails

1. Always inspect (`+"`ntmux ls --json`"+`, `+"`ntmux peek`"+`) before sending prompts to peer sessions.
2. Never `+"`kill`"+`, `+"`restart`"+`, or send `+"`C-c`"+` to another session unless the user explicitly asks you to stop or interrupt that session.
3. Never send commands to your own session (`+"`$NTMUX_SESSION`"+`).
`, apiBase, apiBase, apiBase)
}
