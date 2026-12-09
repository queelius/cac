package themes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/queelius/ntmux/internal/config"
)

// Theme defines both Web UI CSS variables and the full xterm.js 16-color palette.
type Theme struct {
	ID    string            `json:"id"`
	Name  string            `json:"name"`
	UI    map[string]string `json:"ui"`
	Xterm map[string]string `json:"xterm"`
}

// DefaultDir returns ~/.config/ntmux/themes.
func DefaultDir() string {
	return filepath.Join(config.DefaultConfigDir(), "themes")
}

// Builtins returns the built-in common themes.
func Builtins() []Theme {
	return []Theme{
		{
			ID:   "github-dark",
			Name: "GitHub Dark",
			UI: map[string]string{
				"bg": "#0d1117", "bg_panel": "#161b22", "bg_hover": "#1f2631", "bg_active": "#1c2d42",
				"border": "#30363d", "text": "#e6edf3", "muted": "#8b949e", "accent": "#58a6ff",
				"working": "#3fb950", "waiting": "#d29922", "idle": "#7d8590", "exited": "#f85149",
			},
			Xterm: map[string]string{
				"background": "#0d1117", "foreground": "#e6edf3", "cursor": "#58a6ff", "selectionBackground": "#264f78",
				"black": "#484f58", "red": "#ff7b72", "green": "#3fb950", "yellow": "#d29922",
				"blue": "#58a6ff", "magenta": "#bc8cff", "cyan": "#39c5cf", "white": "#b1bac4",
				"brightBlack": "#6e7681", "brightRed": "#ffa198", "brightGreen": "#56d364", "brightYellow": "#e3b341",
				"brightBlue": "#79c0ff", "brightMagenta": "#d2a8ff", "brightCyan": "#56d4dd", "brightWhite": "#f0f6fc",
			},
		},
		{
			ID:   "gruvbox-dark",
			Name: "Gruvbox Dark",
			UI: map[string]string{
				"bg": "#282828", "bg_panel": "#1d2021", "bg_hover": "#32302f", "bg_active": "#3c3836",
				"border": "#504945", "text": "#ebdbb2", "muted": "#a89984", "accent": "#83a598",
				"working": "#b8bb26", "waiting": "#fabd2f", "idle": "#928374", "exited": "#fb4934",
			},
			Xterm: map[string]string{
				"background": "#282828", "foreground": "#ebdbb2", "cursor": "#ebdbb2", "selectionBackground": "#504945",
				"black": "#282828", "red": "#cc241d", "green": "#98971a", "yellow": "#d79921",
				"blue": "#458588", "magenta": "#b16286", "cyan": "#689d6a", "white": "#a89984",
				"brightBlack": "#928374", "brightRed": "#fb4934", "brightGreen": "#b8bb26", "brightYellow": "#fabd2f",
				"brightBlue": "#83a598", "brightMagenta": "#d3869b", "brightCyan": "#8ec07c", "brightWhite": "#ebdbb2",
			},
		},
		{
			ID:   "tokyo-night",
			Name: "Tokyo Night",
			UI: map[string]string{
				"bg": "#1a1b26", "bg_panel": "#16161e", "bg_hover": "#24283b", "bg_active": "#283457",
				"border": "#2f3549", "text": "#c0caf5", "muted": "#787c99", "accent": "#7aa2f7",
				"working": "#9ece6a", "waiting": "#e0af68", "idle": "#565f89", "exited": "#f7768e",
			},
			Xterm: map[string]string{
				"background": "#1a1b26", "foreground": "#c0caf5", "cursor": "#c0caf5", "selectionBackground": "#33467c",
				"black": "#15161e", "red": "#f7768e", "green": "#9ece6a", "yellow": "#e0af68",
				"blue": "#7aa2f7", "magenta": "#bb9af7", "cyan": "#7dcfff", "white": "#a9b1d6",
				"brightBlack": "#414868", "brightRed": "#f7768e", "brightGreen": "#9ece6a", "brightYellow": "#e0af68",
				"brightBlue": "#7aa2f7", "brightMagenta": "#bb9af7", "brightCyan": "#7dcfff", "brightWhite": "#c0caf5",
			},
		},
		{
			ID:   "catppuccin-mocha",
			Name: "Catppuccin Mocha",
			UI: map[string]string{
				"bg": "#1e1e2e", "bg_panel": "#181825", "bg_hover": "#313244", "bg_active": "#313b54",
				"border": "#45475a", "text": "#cdd6f4", "muted": "#a6adc8", "accent": "#89b4fa",
				"working": "#a6e3a1", "waiting": "#f9e2af", "idle": "#7f849c", "exited": "#f38ba8",
			},
			Xterm: map[string]string{
				"background": "#1e1e2e", "foreground": "#cdd6f4", "cursor": "#f5e0dc", "selectionBackground": "#585b70",
				"black": "#45475a", "red": "#f38ba8", "green": "#a6e3a1", "yellow": "#f9e2af",
				"blue": "#89b4fa", "magenta": "#f5c2e7", "cyan": "#94e2d5", "white": "#bac2de",
				"brightBlack": "#585b70", "brightRed": "#f38ba8", "brightGreen": "#a6e3a1", "brightYellow": "#f9e2af",
				"brightBlue": "#89b4fa", "brightMagenta": "#f5c2e7", "brightCyan": "#94e2d5", "brightWhite": "#a6adc8",
			},
		},
		{
			ID:   "dracula",
			Name: "Dracula",
			UI: map[string]string{
				"bg": "#282a36", "bg_panel": "#21222c", "bg_hover": "#343746", "bg_active": "#44475a",
				"border": "#44475a", "text": "#f8f8f2", "muted": "#6272a4", "accent": "#bd93f9",
				"working": "#50fa7b", "waiting": "#f1fa8c", "idle": "#6272a4", "exited": "#ff5555",
			},
			Xterm: map[string]string{
				"background": "#282a36", "foreground": "#f8f8f2", "cursor": "#f8f8f2", "selectionBackground": "#44475a",
				"black": "#21222c", "red": "#ff5555", "green": "#50fa7b", "yellow": "#f1fa8c",
				"blue": "#bd93f9", "magenta": "#ff79c6", "cyan": "#8be9fd", "white": "#f8f8f2",
				"brightBlack": "#6272a4", "brightRed": "#ff6e6e", "brightGreen": "#69ff94", "brightYellow": "#ffffa5",
				"brightBlue": "#d6acff", "brightMagenta": "#ff92df", "brightCyan": "#a4ffff", "brightWhite": "#ffffff",
			},
		},
		{
			ID:   "nord",
			Name: "Nord",
			UI: map[string]string{
				"bg": "#2e3440", "bg_panel": "#242933", "bg_hover": "#3b4252", "bg_active": "#434c5e",
				"border": "#4c566a", "text": "#eceff4", "muted": "#9aa5b8", "accent": "#88c0d0",
				"working": "#a3be8c", "waiting": "#ebcb8b", "idle": "#7b88a1", "exited": "#bf616a",
			},
			Xterm: map[string]string{
				"background": "#2e3440", "foreground": "#d8dee9", "cursor": "#d8dee9", "selectionBackground": "#434c5e",
				"black": "#3b4252", "red": "#bf616a", "green": "#a3be8c", "yellow": "#ebcb8b",
				"blue": "#81a1c1", "magenta": "#b48ead", "cyan": "#88c0d0", "white": "#e5e9f0",
				"brightBlack": "#4c566a", "brightRed": "#bf616a", "brightGreen": "#a3be8c", "brightYellow": "#ebcb8b",
				"brightBlue": "#81a1c1", "brightMagenta": "#b48ead", "brightCyan": "#8fbcbb", "brightWhite": "#eceff4",
			},
		},
		{
			ID:   "solarized-light",
			Name: "Solarized Light",
			UI: map[string]string{
				"bg": "#fdf6e3", "bg_panel": "#eee8d5", "bg_hover": "#e4ddc7", "bg_active": "#d8d0b8",
				"border": "#ccc4ad", "text": "#586e75", "muted": "#839496", "accent": "#268bd2",
				"working": "#859900", "waiting": "#b58900", "idle": "#93a1a1", "exited": "#dc322f",
			},
			Xterm: map[string]string{
				"background": "#fdf6e3", "foreground": "#586e75", "cursor": "#586e75", "selectionBackground": "#eee8d5",
				"black": "#073642", "red": "#dc322f", "green": "#859900", "yellow": "#b58900",
				"blue": "#268bd2", "magenta": "#d33682", "cyan": "#2aa198", "white": "#eee8d5",
				"brightBlack": "#002b36", "brightRed": "#cb4b16", "brightGreen": "#586e75", "brightYellow": "#657b83",
				"brightBlue": "#839496", "brightMagenta": "#6c71c4", "brightCyan": "#93a1a1", "brightWhite": "#fdf6e3",
			},
		},
	}
}

// LoadAll returns built-in themes merged with any custom JSON theme files in dir (or DefaultDir if empty).
func LoadAll(dir string) []Theme {
	if dir == "" {
		dir = DefaultDir()
	}
	byID := make(map[string]Theme)
	order := make([]string, 0, 12)
	for _, t := range Builtins() {
		byID[t.ID] = t
		order = append(order, t.ID)
	}

	entries, err := os.ReadDir(dir)
	if err == nil {
		var customIDs []string
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			var t Theme
			if err := json.Unmarshal(raw, &t); err != nil {
				continue
			}
			if t.ID == "" {
				t.ID = strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			}
			if t.Name == "" {
				t.Name = t.ID
			}
			if _, exists := byID[t.ID]; !exists {
				customIDs = append(customIDs, t.ID)
			}
			byID[t.ID] = t
		}
		sort.Strings(customIDs)
		order = append(order, customIDs...)
	}

	out := make([]Theme, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

// EnsureDir creates ~/.config/ntmux/themes so users can drop custom *.json themes directly into it.
func EnsureDir(dir string) (string, error) {
	if dir == "" {
		dir = DefaultDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}
