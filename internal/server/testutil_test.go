package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/tmux"
)

// Shared helpers for the handler-level tests in this package.

// strongToken is a made-up token of the length `ntmux token` prints.
const strongToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// newGuardServer builds a server on a tmux socket name that nothing uses, for
// tests whose requests are answered before any handler talks to tmux.
func newGuardServer(t *testing.T, token string) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Socket = "ntmux-guard-test-unused"
	cfg.Token = token
	return New(cfg, tmux.NewClient(cfg, tmux.NewExecRunner(cfg, false)))
}

// guardDo sends one request through the full handler chain. host sets the
// Host header when it is not empty.
func guardDo(s *Server, method, target, host string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	if host != "" {
		req.Host = host
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}
