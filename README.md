# ntmux — `ntmux` is Not `tmux` *(actually, it is `tmux`)*

A razor-thin **Web UI, multi-host SSH view, and HTTP/LLM API** over your normal `tmux` server.

Use plain **`tmux`** in your terminal (`tmux new -s mytask`, `tmux ls`, `tmux a`, `Ctrl-b c`, `Ctrl-b %`, `Ctrl-b d`). `ntmux` adds zero lock-in and zero custom multiplexer — it layers a fast, offline-capable Web UI and REST/SSE/WebSocket API directly on top of your real `tmux` sessions, windows, and panes (both local and across remote `tmux` servers over SSH).

```text
                ┌──► Your terminal(s) / SSH   (plain `tmux`, zero wrapper needed)
  native tmux ──┼──► Clean Web UI             (xterm.js, KaTeX/PDF preview, themes, URLs)
 (+ SSH hosts)  └──► Agentic LLMs / scripts   (REST/JSON API + /llms.txt + SSE)
```

![ntmux terminal and Workspace Preview](docs/screenshots/terminal-preview.png)

---

## Install & Run

Requirements: `tmux` (3.x recommended) and `ssh` (optional, for remote hosts).

**From source (with systemd user service on Linux):**

```bash
make service-install   # builds ~/.local/bin/ntmux and enables systemd --user ntmux.service
make linger            # optional: keep running after logout / start at boot
ntmux config init      # writes ~/.config/ntmux/config.toml (mode 0600)
```

**Or via `go install`:**

```bash
go install github.com/queelius/ntmux/cmd/ntmux@latest
ntmux serve
```

Prebuilt Linux and macOS binaries (`amd64` / `arm64`) are attached to each GitHub Release.

Open **`http://127.0.0.1:7682/`** (and **`http://127.0.0.1:7682/llms.txt`** for LLMs).
Run `make` (or `make help`) to see all build, test, and service targets (`make upgrade`, `make restart`, `make logs`, `make test-race`, `make vendor-web`).

---

## Browser URLs

Every view has a real URL, so refresh, bookmarks, Ctrl+click new tabs, and Back/Forward all work naturally:

| URL | View |
|---|---|
| `/` | Terminal view (auto-selects active session) |
| `/s/<id>` | Direct link to a session (e.g. `/s/work`, `/s/train@gpu01`) |
| `/s/<id>?preview=<file>` | Session + Workspace Preview open on a specific file |
| `/split?a=<id1>&b=<id2>` | Side-by-side 2-Up split view |
| `/grid` | Fleet Grid view (one batched screen request) |
| `/dashboard` | Actionable session overview, projects, and remote-control links |

---

## Why `ntmux` + Normal `tmux`

- **100% native `tmux`:** defaults to tmux's `default` socket and loads your own `~/.tmux.conf` untouched (the bundled `tmux.conf` preset is opt-in via `tmux_conf` in `config.toml`). Every `tmux new -s foo` immediately appears in `ntmux`, and every session/window/pane created in `ntmux` immediately appears in `tmux ls`. (Pass `-L <socket>` for an isolated socket.)
- **Multi-machine over SSH (zero remote install):** add remote hosts to `~/.config/ntmux/config.toml` and `ntmux` federates them over SSH ControlMaster so `name@host` sessions appear natively beside local ones with direct `ssh -t host tmux attach` WebSockets (no nested tmux). Transient SSH outages show an unreachable-host warning without disconnecting live terminals.
- **Lean by default, customizable per device:** starts as a clean, full-height terminal with occasional actions tucked into `⋯` and `⚙` (saved per device in `localStorage`, with server-wide `[ui]` defaults in `config.toml`).
- **Offline, self-contained binary:** xterm.js, KaTeX, and marked are embedded into the binary (`make vendor-web`) with gzip + content-hashed immutable caching and lazy loading for preview libraries.
- **Workspace Preview & Compilers (`Alt+Shift+M`):** live-reloading preview drawer for `.pdf`, `.md` (sanitized Markdown + KaTeX math), images, and compiled formats (`.tex`, `.typ`, `.dot`, or any custom `[compilers.<ext>]` in `config.toml`).
- **Pinned Dirs, Projects & Tags:** **Pinned Dirs** stay in the sidebar (`meta.json`) as persistent folder bookmarks even when 0 tmux sessions are running; live session **Projects** (1 group per session, drag-and-drop between Project groups) and **Tags** (filter chips) live directly in tmux user options (`@ntmux_*`).
- **Local-terminal & native-browser feel:** real `<a href="/s/...">` session links (Ctrl/middle-click opens a new tab), Back/Forward navigation, plain `Alt+<key>` passthrough (`ntmux` chrome uses `Alt+Shift+K/M/S/C`), WebGL `xterm.js` with 5ms PTY coalescing, OSC 52 copy/paste, drag-and-drop image upload, font zoom (`Ctrl+=/-`), and Chrome PWA support.

---

## Configuration (`~/.config/ntmux/config.toml`)

Everything works with zero config. Run `ntmux config init` to generate a commented starter file:

```toml
socket = "default"
listen = "127.0.0.1:7682"
# token = "..."            # generate with `ntmux token` (or pass --token-file)
# strict_hosts = false     # set true to allow only hosts listed under [hosts]
# allowed_hosts = []       # extra Host headers allowed when running without a token
# tmux_conf = ""           # optional: path to a custom tmux.conf (default uses ~/.tmux.conf)

# Server-wide Web UI defaults (individual browsers can still override via ⚙)
[ui]
theme = "gruvbox-dark"    # 7 built-in themes + ~/.config/ntmux/themes/*.json
font_size = 13
auto_compile = false      # auto-compile .tex/.typ/.dot on save in Preview
composer = false          # prompt composer dock below terminal

# Preview compilers (built-in defaults: tex -> .pdf, typ -> .pdf, dot -> .svg)
# Placeholders: {file}, {path}, {stem}, {dir}, {output}. Set cmd = [] to disable.
[compilers.tex]
cmd = ["latexmk", "-norc", "-pdf", "-interaction=nonstopmode", "-halt-on-error", "-no-shell-escape", "{file}"]
output_ext = ".pdf"
timeout_sec = 30

# Remote SSH hosts (zero daemon needed on remote — just ssh + tmux)
# [hosts.gpu01]
# ssh_target = "user@gpu01"
# default_dir = "~"
```

---

## HTTP API (`/llms.txt`)

| Method & Path | Purpose |
|---|---|
| `GET /llms.txt` | Self-describing API guide for agentic LLMs |
| `GET /api/sessions` | List local + SSH sessions (status, windows, panes, project, tags, remote URL, tail) |
| `POST /api/sessions` | Create session `{preset, name, cwd, cmd, host, note}` |
| `GET /api/sessions/{id}/screen?lines=100&clean=0` | Live pane capture (`clean=1` strips ANSI & TUI chrome) |
| `GET /api/screens?id=a&id=b@host&lines=25&clean=1` | Batched pane reads in one request (used by Fleet Grid) |
| `POST /api/sessions/{id}/send` | Safely paste `{text, enter}` or send `{keys: ["C-c"]}` |
| `POST /api/sessions/{id}/wait` | Long-poll until `{for: ["idle","waiting","exited"], timeout_sec}` |
| `POST /api/sessions/{id}/windows` | Create native tmux window `{name, cwd, cmd}` |
| `POST /api/sessions/{id}/windows/{win}/select` / `rename` | Select or rename native tmux window |
| `DELETE /api/sessions/{id}/windows/{win}` | Close native tmux window |
| `POST /api/sessions/{id}/split` | Split active pane natively (`{direction: "h"\|"v"}`) |
| `POST /api/sessions/{id}/panes/{pane}/select` / `DELETE` | Focus or close pane (`%N`) |
| `POST /api/sessions/{id}/pin` / `note` / `tags` / `project` / `rename` | Session organization & lifecycle |
| `GET` / `POST` / `DELETE /api/pinned-dirs` | Persistent pinned directories |
| `POST /api/upload` & `GET /api/file?path=...` | Image paste upload & inline file serving |
| `POST /api/compile` | Compile a workspace file via `[compilers.<ext>]` in `config.toml` |
| `GET /api/events` | Server-Sent Events stream of live session snapshots |
| `WS /ws/sessions/{id}?cols=120&rows=36` | Raw PTY WebSocket attached to tmux |

---

## Security & Internet Exposure

`ntmux` provides direct shell access to your `tmux` sessions, so it is hardened for remote/internet exposure:

- **Fail-closed non-loopback bind (token + HTTPS):** `ntmux serve` refuses to bind any non-loopback address (`0.0.0.0`, LAN IP, etc.) without both a configured token (generate a 256-bit token with `ntmux token` and set `token = "..."` in `~/.config/ntmux/config.toml`, `NTMUX_TOKEN`, or `--token-file`) and TLS (`--tls-cert` + `--tls-key`). Loopback binds (`127.0.0.1`) require neither; pass `--insecure-http` (and/or `--insecure-no-auth`) only on a trusted private/WireGuard network.
- **No tokens in URLs or `localStorage`:** Browsers sign in via `POST /api/auth/login`, which sets an `HttpOnly; SameSite=Strict` (and `Secure` over HTTPS) HMAC-signed session cookie. Scripts and LLMs use `Authorization: Bearer <token>`. Query-string `?token=` is rejected.
- **Origin & CSRF protection:** Strict Same-Origin (scheme + host) verification on WebSocket upgrades and cookie-authenticated state-changing requests (`allowed_origins` configurable in `config.toml`).
- **Brute-force rate limiting & headers:** Per-IP auth rate limiting (`429 Too Many Requests`; a signed-in browser and a long token keep working during a lockout), `X-Frame-Options: SAMEORIGIN`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Resource-Policy: same-origin`, a Content-Security-Policy on the Web UI, `HSTS` over HTTPS, sanitized Markdown previews, sandboxed SVG/HTML serving, and `/api/file` + `/api/compile` restricted to `$HOME` and `/tmp`.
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
