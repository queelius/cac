package server

import (
	"net/http"
	"testing"
)

func TestRequestGuardBlocksCrossSiteAndRebinding(t *testing.T) {
	s := newGuardServer(t, "")
	create := `{"name":"x","cmd":["true"]}`

	cases := []struct {
		name   string
		method string
		target string
		host   string
		hdr    map[string]string
		body   string
		want   int
	}{
		{"cross-site text/plain POST (classic CSRF)", "POST", "/api/sessions", "127.0.0.1:7682",
			map[string]string{"Origin": "https://evil.example", "Content-Type": "text/plain;charset=UTF-8"}, create, http.StatusForbidden},
		{"cross-site POST flagged only by Sec-Fetch-Site", "POST", "/api/sessions", "127.0.0.1:7682",
			map[string]string{"Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"}, create, http.StatusForbidden},
		{"same-site but other port", "POST", "/api/sessions", "localhost:7682",
			map[string]string{"Origin": "http://localhost:3000", "Content-Type": "application/json"}, create, http.StatusForbidden},
		{"sandboxed page (Origin: null)", "POST", "/api/sessions", "127.0.0.1:7682",
			map[string]string{"Origin": "null", "Content-Type": "application/json"}, create, http.StatusForbidden},
		{"no Origin, form body (old browser form post)", "POST", "/api/sessions", "127.0.0.1:7682",
			map[string]string{"Content-Type": "text/plain"}, create, http.StatusUnsupportedMediaType},
		{"cross-site GET with side effects (img tag)", "GET", "/api/sessions?host=x", "127.0.0.1:7682",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, "", http.StatusForbidden},
		{"cross-site logout", "POST", "/api/auth/logout", "127.0.0.1:7682",
			map[string]string{"Origin": "https://evil.example"}, "", http.StatusForbidden},
		{"DNS rebinding: API", "GET", "/api/health", "attacker.example:7682", nil, "", http.StatusForbidden},
		{"DNS rebinding: page", "GET", "/", "attacker.example:7682", nil, "", http.StatusForbidden},
		{"DNS rebinding: WebSocket with matching Origin", "GET", "/ws/sessions/x", "attacker.example:7682",
			map[string]string{"Origin": "http://attacker.example:7682"}, "", http.StatusForbidden},

		{"same-origin health", "GET", "/api/health", "127.0.0.1:7682",
			map[string]string{"Origin": "http://127.0.0.1:7682", "Sec-Fetch-Site": "same-origin"}, "", http.StatusOK},
		{"localhost name", "GET", "/api/health", "localhost:7682", nil, "", http.StatusOK},
		{"IPv6 loopback", "GET", "/api/health", "[::1]:7682", nil, "", http.StatusOK},
		{"cross-site navigation to the UI still loads", "GET", "/", "127.0.0.1:7682",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, "", http.StatusOK},
		{"curl-style logout without Origin", "POST", "/api/auth/logout", "127.0.0.1:7682", nil, "", http.StatusOK},
	}
	for _, c := range cases {
		if got := guardDo(s, c.method, c.target, c.host, c.hdr, c.body).Code; got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}

	if got := guardDo(s, "GET", "/api/health", "127.0.0.1:7682", nil, "").Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Errorf("Cross-Origin-Resource-Policy = %q, want same-origin", got)
	}
}

func TestRequestGuardHostAllowList(t *testing.T) {
	s := newGuardServer(t, "")
	s.Cfg.AllowedHosts = []string{"devbox.lan"}
	s.Cfg.AllowedOrigins = []string{"https://ntmux.example.org"}
	for host, want := range map[string]int{
		"devbox.lan:7682":      http.StatusOK,
		"DEVBOX.LAN":           http.StatusOK,
		"ntmux.example.org":    http.StatusOK,
		"other.lan:7682":       http.StatusForbidden,
		"devbox.lan.evil.test": http.StatusForbidden,
		"192.168.1.20:7682":    http.StatusOK,
	} {
		if got := guardDo(s, "GET", "/api/health", host, nil, "").Code; got != want {
			t.Errorf("Host %q: got %d, want %d", host, got, want)
		}
	}

	// With a token the cookie is bound to the real host name, so any Host is
	// served (reverse proxies), but cross-site writes are still refused.
	st := newGuardServer(t, "tok")
	if got := guardDo(st, "GET", "/api/health", "ntmux.example.net", nil, "").Code; got != http.StatusOK {
		t.Errorf("token mode, proxy host: got %d, want 200", got)
	}
	if got := guardDo(st, "POST", "/api/auth/login", "ntmux.example.net",
		map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"}, `{"token":"tok"}`).Code; got != http.StatusForbidden {
		t.Errorf("token mode, cross-site login: got %d, want 403", got)
	}
	// Behind a TLS-terminating proxy the browser's Origin is https. It counts as
	// same-origin only when the proxy is trusted and says the request was https.
	proxied := map[string]string{"Origin": "https://ntmux.example.net", "Content-Type": "application/json"}
	if got := guardDo(st, "POST", "/api/auth/login", "ntmux.example.net", proxied, `{"token":"tok"}`).Code; got != http.StatusForbidden {
		t.Errorf("token mode, https Origin on a plain-http request: got %d, want 403", got)
	}
	st.Cfg.TrustProxy = true
	proxied["X-Forwarded-Proto"] = "https"
	if got := guardDo(st, "POST", "/api/auth/login", "ntmux.example.net", proxied, `{"token":"tok"}`).Code; got != http.StatusOK {
		t.Errorf("token mode, proxied same-origin login: got %d, want 200", got)
	}
	// An origin listed in allowed_origins is accepted whatever Host the proxy passes on.
	st.Cfg.TrustProxy = false
	st.Cfg.AllowedOrigins = []string{"https://ntmux.example.net"}
	if got := guardDo(st, "POST", "/api/auth/login", "127.0.0.1:7682",
		map[string]string{"Origin": "https://ntmux.example.net", "Content-Type": "application/json"}, `{"token":"tok"}`).Code; got != http.StatusOK {
		t.Errorf("token mode, allow-listed origin: got %d, want 200", got)
	}
}
