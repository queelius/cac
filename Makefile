PREFIX ?= $(HOME)/.local/bin
UNIT_DIR ?= $(HOME)/.config/systemd/user
SERVICE := ntmux.service

.PHONY: build test test-race install clean service-install service-uninstall start stop restart status logs vendor-web

build:
	go build -o ntmux ./cmd/ntmux

test:
	go test -v ./...

test-race:
	go test -v -race -cover ./...

# Re-download the pinned frontend libraries embedded in the binary (see scripts/vendor-web.sh).
vendor-web:
	./scripts/vendor-web.sh

install: build
	mkdir -p $(PREFIX)
	install -m 0755 ntmux $(PREFIX)/ntmux

clean:
	rm -f ntmux cac

service-install: install
	mkdir -p $(UNIT_DIR)
	install -m 0644 contrib/$(SERVICE) $(UNIT_DIR)/$(SERVICE)
	systemctl --user daemon-reload
	systemctl --user enable --now $(SERVICE)

service-uninstall:
	-systemctl --user disable --now $(SERVICE)
	rm -f $(UNIT_DIR)/$(SERVICE)
	systemctl --user daemon-reload

start:
	systemctl --user start $(SERVICE)

stop:
	systemctl --user stop $(SERVICE)

restart:
	systemctl --user restart $(SERVICE)

status:
	systemctl --user status $(SERVICE) --no-pager

logs:
	journalctl --user -u $(SERVICE) -n 50 --no-pager
