# cac — Coding Agent Console

A lightweight, Unix-native console for running, monitoring, and controlling interactive CLI coding agents (`claude`, `codex`, `agy`, shells, and remote SSH sessions) from **your terminal, over SSH, from a simple Web UI, or via an HTTP API for agentic LLMs**.

**Design principle: KISS.** `cac` does not reinvent terminal emulation or session persistence. Every session is a plain `tmux` session on an isolated socket (`tmux -L cac`), one session per agent/task. No database, no remote daemon, no JavaScript build pipeline — one single Go binary.

```text
             ┌──► Your terminal(s) / SSH   (native tmux attach + cac CLI)
tmux -L cac ─┼──► Agentic LLMs / scripts   (REST/JSON API + /llms.txt + SSE)
  (+ ssh)    └──► Simple Web UI            (single embedded HTML + xterm.js over WS)
```

---

## Install

Requirements: `tmux` (3.x recommended) and `ssh` (for remote hosts).

```bash
make install          # installs `cac` to ~/.local/bin/cac
cac config init       # writes starter ~/.config/cac/config.toml & tmux.conf
make service-install  # installs & enables systemd --user cac-serve.service
```

Makefile service controls: `make start`, `make stop`, `make restart`, `make status`, `make logs`, `make service-uninstall`.

---

## Quickstart

```bash
# Start a plain shell in your repo (recommended — run claude/codex/agy manually inside it)
cd ~/github/myrepo && cac new          # or: cac new -n mytask

# Or launch a preset directly (-d detaches; omit -d to attach immediately)
cac new claude ~/github/myrepo -d
cac new codex  ~/github/myrepo -d
cac new agy    ~/github/myrepo -d

# Organize with persistent projects & multi-tags, annotate, dump logs, or pop into Ghostty
cac pin myrepo
cac tag myrepo math lean paper
cac project myrepo pequalnp
cac note myrepo "waiting on benchmark"
cac open myrepo                        # print/open detected remote-control URL
cac log myrepo -n 5000 > session.log
cac pop myrepo
cac omni                               # launch Omni fleet commander (CLAUDE/AGENTS/GEMINI.md)
cac dashboard                          # print fleet telemetry summary
cac themes                             # list built-in & custom ~/.config/cac/themes/*.json

# Discover & safely import idle Ghostty tabs (active tabs bypassed by default)
cac import ghostty                     # dry-run preview
cac import ghostty --apply --stop-old  # migrate all idle tabs

# See everything running (local + configured SSH hosts) with live status & tail
cac ls
cac ls --json | jq '.[] | select(.status == "waiting")'

# Interactive picker (or native tmux live-preview tree if already inside cac)
cac

# Attach / detach any session from any terminal (or over SSH)
cac attach myrepo-claude
cac attach train-codex@gpu01

# Jump straight to the next agent waiting on approval/input
cac next

# Scriptable Unix control
cac peek myrepo-codex -n 80
cat prompt.md | cac send myrepo-codex
cac keys myrepo-codex C-c
cac wait myrepo-codex --for idle,waiting --peek
cac kill myrepo-codex

# Launch the simple Web UI + HTTP/LLM API (default 127.0.0.1:7681)
cac serve
```

Pass `-v` before any command (`cac -v ls`) to print the exact underlying `tmux` / `ssh` commands `cac` runs.

---

## Simple Web Interface (`cac serve`)

Open `http://127.0.0.1:7681` (or tunnel remotely via `ssh -L 7681:127.0.0.1:7681 mybox`, or bind on Tailscale with `--token`):

- **Themes (`~/.config/cac/themes/*.json`):** 7 built-in themes (Gruvbox Dark, GitHub Dark, Tokyo Night, Catppuccin Mocha, Dracula, Nord, Solarized Light) plus custom JSON themes updating both UI chrome and live `xterm.js` palettes instantly.
- **Fast, zero-blink WebGL terminal + Composer:** WebGL renderer, 5ms PTY WebSocket coalescing, debounced resize, and an upward-expanding bottom Composer (`Enter` sends, `Shift+Enter` inserts newline with zero terminal flicker, `↑`/`↓` prompt history, **`Ctrl+V` / attach image paste**).
- **KaTeX Math, Markdown & Inline Graphics (`∑ Render`, `Alt+M`):** toggleable HTML reader rendering clean scrollback with KaTeX math (`$...$`, `$$...$$`, `\(...\)`, `\[...\]`), GFM tables, `:cac:img /path.png` / detected local plots, and `:cac:note` callouts.
- **Persistent Projects & Multi-Tag Sidebar:** group by `Flat | Project | Tag` (sessions with multiple tags appear under each tag), filter by tag chips, persisted across restarts in `~/.local/state/cac/meta.json`.
- **Remote Control URL Detection:** automatically detects `claude.ai/code/...`, Antigravity remote, Codex cloud, and tunnel URLs and surfaces a clickable **`↗ Remote`** link.
- **Interactive 2-up Split, Fleet Grid, Telemetry Dashboard & Omni:** side-by-side live terminals, fleet cards, telemetry breakdown, and one-click **`✦ Omni`** fleet-commander launcher (`~/.local/state/cac/omni/INSTRUCTIONS.md` symlinked to `CLAUDE.md`, `AGENTS.md`, `GEMINI.md`).

---

## HTTP API for Agentic LLMs

Every `cac serve` instance exposes a self-documenting `/llms.txt` endpoint (`curl http://127.0.0.1:7681/llms.txt`):

| Method & Path | Purpose |
|---|---|
| `GET /llms.txt` | Self-contained plain-text API guide for LLMs |
| `GET /api/sessions` | List all local + remote sessions with status (`working`, `waiting`, `idle`, `exited`) |
| `POST /api/sessions` | Spawn session `{preset, name, cwd, cmd, host, note}` |
| `GET /api/sessions/{id}/screen?lines=100` | Read live pane output (`ansi=0` or `ansi=1`) |
| `POST /api/sessions/{id}/send` | Safely paste `{text, enter}` or send `{keys: ["C-c"]}` |
| `POST /api/sessions/{id}/wait` | Long-poll until `{for: ["idle","waiting","exited"], timeout_sec}` |
| `POST /api/sessions/{id}/restart` | Respawn pane with original command |
| `POST /api/sessions/{id}/rename` | Rename session `{"name": "new-name"}` |
| `POST /api/sessions/{id}/pin` | Pin or unpin session `{"pinned": true}` |
| `POST /api/sessions/{id}/note` | Set or clear note `{"note": "..."}` |
| `DELETE /api/sessions/{id}` | Kill session |
| `GET /api/events` | Server-Sent Events stream of live session snapshots |
| `WS /ws/sessions/{id}?cols=120&rows=36` | Raw PTY WebSocket (`{"type":"resize","cols":...,"rows":...}`) |

Session IDs are `<name>` for local sessions and `<name>@<host>` for remote SSH hosts.

Optional authentication: set `--token <secret>` (or `CAC_TOKEN` / `token` in `config.toml`), passed via `Authorization: Bearer <secret>` or `?token=<secret>`.

---

## Remote SSH Consolidation (Zero Remote Daemon)

Only `ssh` and `tmux` are needed on remote machines.

1. **Speed up SSH globally (~30ms per command)** by adding ControlMaster to `~/.ssh/config`:
   ```sshconfig
   Host *
     ControlMaster auto
     ControlPath ~/.ssh/cm-%r@%h:%p
     ControlPersist 10m
   ```
2. **Add remote hosts to `~/.config/cac/config.toml`** (optional — you can also pass `--host any-ssh-host` ad-hoc):
   ```toml
   [hosts.gpu01]
   ssh_target = "spinoza@gpu01"
   socket = "cac"
   default_dir = "~/github"
   ```
3. Or wrap an ad-hoc remote session inside your local `cac` server:
   ```bash
   cac new --ssh gpu01 codex
   ```

---

## Mastering the Underlying Unix Tools (`cac cheatsheet`)

Because `cac` is a thin layer over `tmux -L cac`, learning these 5 bindings gives you total control anywhere:

| Key / Command | What it does |
|---|---|
| **`Alt-g`** (or **`Ctrl-b s`**) | Open tmux's built-in live-preview session tree (arrows preview, `Enter` switches, `x` kills) |
| **`Ctrl-b d`** | Detach cleanly — the agent keeps running in the background |
| **`Ctrl-b [`** | Scroll & copy mode (`Space` select, `Enter` copy, `q` exit; mouse wheel also works) |
| **`Ctrl-b R`** | Restart an exited/crashed pane (`remain-on-exit on` preserves crash output) |
| **`ssh -t host 'tmux -L cac attach -t name'`** | Native SSH attach with zero `cac` binary required on your client machine |

---

## Optional: Instant Claude Code Status Hooks

`cac` detects `working` / `waiting` / `idle` / `exited` automatically via terminal activity and prompt heuristics. For instant, exact transitions in Claude Code, you can wire `cac status` into `~/.claude/settings.json` hooks (no-op when `$CAC_SESSION` is unset):

```json
{
  "hooks": {
    "Notification": [{ "hooks": [{ "type": "command", "command": "[ -n \"$CAC_SESSION\" ] && cac status waiting || true" }] }],
    "Stop":         [{ "hooks": [{ "type": "command", "command": "[ -n \"$CAC_SESSION\" ] && cac status idle || true" }] }]
  }
}
```
