# ntmux — `ntmux` is Not `tmux` *(actually, it is `tmux`)*

A razor-thin **Web UI, multi-host SSH view, and HTTP/LLM API** over your normal `tmux` server.

Use plain **`tmux`** in your terminal (`tmux new -s mytask`, `tmux ls`, `tmux a`, `Ctrl-b c`, `Ctrl-b %`, `Ctrl-b d`). `ntmux` adds zero lock-in and zero custom multiplexer — it simply puts a fast, modern Web UI and clean REST/SSE/WebSocket API directly on top of your real `tmux` sessions, windows, and panes (both local and across independent remote `tmux` servers over SSH).

```text
                ┌──► Your terminal(s) / SSH   (plain `tmux`, zero wrapper needed)
  native tmux ──┼──► Simple Web UI            (xterm.js WebGL, windows/panes, KaTeX, images, themes)
 (+ SSH hosts)  └──► Agentic LLMs / scripts   (REST/JSON API + /llms.txt + SSE)
```

---

## Install & Run

Requirements: `tmux` (3.x recommended) and `ssh` (optional, for remote hosts).

```bash
make service-install   # builds ~/.local/bin/ntmux and enables systemd --user ntmux.service
ntmux config init      # writes ~/.config/ntmux/config.toml & tmux.conf
```

Open **`http://127.0.0.1:7682/`** (and **`http://127.0.0.1:7682/llms.txt`** for LLMs).

Makefile service controls: `make start`, `make stop`, `make restart`, `make status`, `make logs`, `make service-uninstall`.

---

## Why `ntmux` + Normal `tmux`

- **100% native `tmux`:** defaults to tmux's normal `default` socket — every `tmux new -s foo` immediately shows up in `ntmux`, and every session/window/pane created in `ntmux` immediately shows up in `tmux ls`. (Pass `-L <socket>` if you ever want an isolated socket.)
- **Native windows & panes:** create, switch, rename, split (`Split ⬌` / `Split ⬍`), and close real `tmux` windows and panes right in the Web UI, synced live with `Ctrl-b c` / `Ctrl-b %` / `Ctrl-b "` in Ghostty or any terminal.
- **Multi-machine over SSH (zero remote install):** plain `tmux` has no built-in way to unite two independent `tmux` servers on different machines. Add remote hosts to `~/.config/ntmux/config.toml` and `ntmux` federates them over SSH ControlMaster (~30ms) so `name@host` sessions appear natively beside local ones with direct `ssh -t host tmux attach` WebSockets (no nested tmux!).
- **Fast, zero-blink Web UI:**
  - **Themes (`~/.config/ntmux/themes/*.json`):** 7 built-in themes (Gruvbox Dark, GitHub Dark, Tokyo Night, Catppuccin Mocha, Dracula, Nord, Solarized Light) + drop-in custom JSON themes.
  - **WebGL `xterm.js` + 5ms PTY coalescing + upward-expanding Composer:** `Enter` sends, `Shift+Enter` adds a newline with zero terminal flicker, `↑`/`↓` prompt history, and **`Ctrl+V` / `📎` image paste** (uploads to `/tmp/ntmux-uploads-<uid>/` and attaches path for CLI coding agents).
  - **KaTeX Math, Markdown & Inline Graphics (`∑ Render`, `Alt+M`):** pre-Markdown KaTeX extraction handles multi-line and tmux-wrapped `$$...$$` / `\[...\]` / `$...$`, GFM tables, `:ntmux:img /path.png`, `:ntmux:note`, and detected local image paths.
  - **Persistent Projects & Multi-Tags:** group by `Flat | Project | Tag`, filter by tag chips, persisted in `~/.local/state/ntmux/meta.json`.
  - **Remote Control URL Detection:** detects `claude.ai/code/...`, Antigravity remote, Codex cloud, and tunnel URLs (`↗ Remote`).
  - **2-up Split, Fleet Grid, Telemetry Dashboard, Command Palette (`Alt+K`), and `✦ Omni`:** side-by-side interactive terminals, telemetry breakdown, and one-click Omni fleet commander (`~/.local/state/ntmux/omni/INSTRUCTIONS.md` symlinked to `CLAUDE.md`, `AGENTS.md`, `GEMINI.md`).

---

## HTTP API (`/llms.txt`)

| Method & Path | Purpose |
|---|---|
| `GET /llms.txt` | Self-describing API guide for agentic LLMs |
| `GET /api/sessions` | List local + SSH sessions (with status, windows, panes, project, tags, remote URL, clean tail) |
| `POST /api/sessions` | Create session `{preset, name, cwd, cmd, host, note}` |
| `GET /api/sessions/{id}/screen?lines=100&clean=0` | Read pane output (`clean=1` strips ANSI & TUI chrome) |
| `POST /api/sessions/{id}/send` | Safely paste `{text, enter}` or send `{keys: ["C-c"]}` |
| `POST /api/sessions/{id}/wait` | Long-poll until `{for: ["idle","waiting","exited"], timeout_sec}` |
| `POST /api/sessions/{id}/windows` | Create native tmux window `{name, cwd, cmd}` |
| `POST /api/sessions/{id}/windows/{win}/select` | Select native tmux window |
| `POST /api/sessions/{id}/windows/{win}/rename` | Rename native tmux window `{name}` |
| `DELETE /api/sessions/{id}/windows/{win}` | Close native tmux window |
| `POST /api/sessions/{id}/split` | Split active pane natively (`{direction: "h"\|"v"}`) |
| `POST /api/sessions/{id}/panes/{pane}/select` | Focus pane (`%N`) |
| `DELETE /api/sessions/{id}/panes/{pane}` | Close pane (`%N`) |
| `POST /api/sessions/{id}/pin` / `note` / `tags` / `project` / `rename` | Session organization & lifecycle |
| `POST /api/omni` | Launch/focus Omni fleet commander |
| `POST /api/upload` & `GET /api/file?path=...` | Image paste upload & inline image serving |
| `GET /api/events` | Server-Sent Events stream of live session snapshots |
| `WS /ws/sessions/{id}?cols=120&rows=36` | Raw PTY WebSocket attached to tmux |
