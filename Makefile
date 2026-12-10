PREFIX   ?= $(HOME)/.local/bin
UNIT_DIR ?= $(HOME)/.config/systemd/user
SERVICE  := ntmux.service
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')
LDFLAGS  := $(if $(VERSION),-ldflags "-X github.com/queelius/ntmux/internal/server.Version=$(VERSION)")

.DEFAULT_GOAL := help
.PHONY: help build check test test-race install upgrade clean service-install service-uninstall linger start stop restart status logs logs-follow vendor-web

help: ## Show available targets and options
	@printf "Usage: make <target> [PREFIX=$(PREFIX)] [UNIT_DIR=$(UNIT_DIR)]\n\n"
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Compile ./ntmux binary with version stamped from git
	go build $(LDFLAGS) -o ntmux ./cmd/ntmux

check: ## Run CI checks (gofmt, go vet, inline JS syntax, race tests)
	@unfmt="$$(gofmt -l .)"; \
	if [ -n "$$unfmt" ]; then \
		echo "gofmt needed:"; echo "$$unfmt"; exit 1; \
	fi
	go vet ./...
	@printf '%s\n' \
		'import html.parser, subprocess, sys, tempfile' \
		'class P(html.parser.HTMLParser):' \
		'    def __init__(self): super().__init__(); self.inside = False; self.scripts = []; self.buf = []' \
		'    def handle_starttag(self, t, a):' \
		'        if t == "script" and not dict(a).get("src"): self.inside = True; self.buf = []' \
		'    def handle_endtag(self, t):' \
		'        if t == "script" and self.inside: self.inside = False; self.scripts.append("".join(self.buf))' \
		'    def handle_data(self, d):' \
		'        if self.inside: self.buf.append(d)' \
		'p = P(); p.feed(open("internal/server/web/index.html").read())' \
		'assert p.scripts, "no inline <script> blocks found"' \
		'for sc in p.scripts:' \
		'    with tempfile.NamedTemporaryFile("w", suffix=".js") as f:' \
		'        f.write(sc); f.flush()' \
		'        r = subprocess.run(["node", "--check", f.name], capture_output=True, text=True)' \
		'        if r.returncode != 0: sys.exit(r.stderr)' \
		| python3 -
	go test -v -race -cover ./...

test: ## Run unit and integration tests
	go test -v ./...

test-race: ## Run tests with race detector and coverage
	go test -v -race -cover ./...

vendor-web: ## Re-download pinned frontend libraries embedded in the binary
	./scripts/vendor-web.sh

install: build ## Build and install binary to $(PREFIX)/ntmux
	mkdir -p $(PREFIX)
	install -m 0755 ntmux $(PREFIX)/ntmux

upgrade: install restart ## Build, install, and restart the running user service

clean: ## Remove built binaries from repo root
	rm -f ntmux cac

service-install: install ## Install, enable, and start systemd user service
	mkdir -p $(UNIT_DIR)
	install -m 0644 contrib/$(SERVICE) $(UNIT_DIR)/$(SERVICE)
	systemctl --user daemon-reload
	systemctl --user enable --now $(SERVICE)

service-uninstall: ## Stop, disable, and remove systemd user service
	-systemctl --user disable --now $(SERVICE)
	rm -f $(UNIT_DIR)/$(SERVICE)
	systemctl --user daemon-reload

linger: ## Keep user service running after logout / start at boot
	loginctl enable-linger $(USER)

start: ## Start systemd user service
	systemctl --user start $(SERVICE)

stop: ## Stop systemd user service
	systemctl --user stop $(SERVICE)

restart: ## Restart systemd user service (never kills tmux sessions)
	systemctl --user restart $(SERVICE)

status: ## Show systemd user service status
	systemctl --user status $(SERVICE) --no-pager

logs: ## Show last 50 lines of service logs
	journalctl --user -u $(SERVICE) -n 50 --no-pager

logs-follow: ## Follow service logs live
	journalctl --user -u $(SERVICE) -f
