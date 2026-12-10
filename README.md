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
  - **2-up Split, Fleet Grid, Telemetry Dashboard & Command Palette (`Alt+K`):** side-by-side interactive terminals, fleet cards, and telemetry breakdown by status/agent/project/tag.

---

## HTTP API (`/llms.txt`)

| Method & Path | Purpose |
|---|---|
| `GET /llms.txt` | Self-describing API guide for agentic LLMs |
| `GET /api/sessions` | List local + SSH sessions (with status, windows, panes, project, tags, remote URL, clean tail) |
| `POST /api/sessions` | Create session `{preset, name, cwd, cmd, host, note}` |
| `GET /api/sessions/{id}/screen?lines=100&clean=0` | Read pane output (`clean=1` strips ANSI & TUI chrome) |
| `GET /api/screens?id=a&id=b@host&lines=25&clean=1` | Read many panes in one request (used by the Fleet Grid) |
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
| `POST /api/upload` & `GET /api/file?path=...` | Image paste upload & inline image serving |
| `POST /api/compile` | Compile a workspace file via `[compilers.<ext>]` in `config.toml` (defaults: `.tex`, `.typ`, `.dot`) |
| `GET /api/events` | Server-Sent Events stream of live session snapshots |
| `WS /ws/sessions/{id}?cols=120&rows=36` | Raw PTY WebSocket attached to tmux |

---

## Security & Internet Exposure

`ntmux` provides direct shell access to your `tmux` sessions, so it is hardened for remote/internet exposure:

- **Fail-closed non-loopback bind:** `ntmux serve` refuses to bind any non-loopback address (`0.0.0.0`, LAN IP, etc.) without a strong token. Generate a 256-bit token with `ntmux token` and set `token = "..."` in `~/.config/ntmux/config.toml` (or `NTMUX_TOKEN` / `--token`).
- **No tokens in URLs or `localStorage`:** Browsers sign in via `POST /api/auth/login`, which sets an `HttpOnly; SameSite=Strict` (and `Secure` over HTTPS) HMAC-signed session cookie. Scripts and LLMs use `Authorization: Bearer <token>`. Query-string `?token=` is rejected.
- **Cross-Site WebSocket Hijacking (CSWSH) protection:** Strict Same-Origin verification on WebSocket upgrades (`allowed_origins` configurable in `config.toml`).
- **Brute-force rate limiting & headers:** Per-IP auth rate limiting (`429 Too Many Requests`; a signed-in browser and a long token keep working during a lockout), `X-Frame-Options: SAMEORIGIN`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Resource-Policy: same-origin`, a Content-Security-Policy on the Web UI, `HSTS` over HTTPS, sandboxed SVG serving, and `/api/file` restricted to `$HOME` and `/tmp`.
- **Cross-site request and DNS-rebinding protection:** Requests that a browser marks as coming from another site are refused, and so are state-changing requests whose body is not JSON, an image or a form upload. Without a token, the `Host` header must be an IP address or `localhost`; list any other name you use in `allowed_hosts = ["devbox.lan"]`.
- **Same account only (Linux, no token):** On loopback without a token, `ntmux` answers only connections made by your own account (and root), so other people on a shared machine cannot drive your shells. A proxy or tunnel that runs under a different account needs a token, or `allow_other_local_users = true`.
- **Keep the token out of `ps` and out of readable files:** prefer `--token-file ~/.config/ntmux/token` (mode `0600`) or `token = "..."` in `config.toml` (written `0600` by `ntmux config init`) over `--token` on the command line. `ntmux` warns when a token file is readable by others or the token is short.
- **SSH hosts:** any `name@host` is tried as an ssh destination by default. Set `strict_hosts = true` to allow only the hosts listed under `[hosts]`.
- **Recommended internet topologies:**
  - **Tailscale:** `tailscale serve 7682` (keeps `ntmux` on `127.0.0.1:7682` with Tailscale HTTPS + ACLs). Set a token, or without one add your `*.ts.net` name to `allowed_hosts`; then everyone your tailnet ACLs let in gets your shells.
  - **Reverse proxy (Caddy / nginx / Cloudflare Tunnel):** `ntmux token > ~/.config/ntmux/token && chmod 600 ~/.config/ntmux/token`, then run `ntmux serve --listen 127.0.0.1:7682 --token-file ~/.config/ntmux/token --trust-proxy` behind HTTPS. With `--trust-proxy` the client address is taken from the last `X-Forwarded-For` entry, the one your own proxy adds.
  - **Direct native TLS:** `ntmux serve --listen 0.0.0.0:7682 --token-file ~/.config/ntmux/token --tls-cert fullchain.pem --tls-key privkey.pem`.

---

## Platform Support

- **Linux:** First-class support, including `systemd` user services (`make service-install`, `make linger`, `make upgrade`). Run `make` to see all targets.
- **macOS:** Runs natively wherever `tmux` and Go are installed (`make install && ntmux serve`).
- **Windows:** Requires **WSL2** for the `ntmux` server (since `tmux` and PTYs are Unix-only). Windows browsers can connect directly to `http://localhost:7682` via WSL2 port forwarding, or to any remote Linux/macOS host.


