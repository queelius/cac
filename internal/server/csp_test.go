package server

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestIndexContentSecurityPolicy(t *testing.T) {
	s := newAssetTestServer(t)
	for _, path := range []string{"/", "/s/demo", "/grid"} {
		rec := guardDo(s, "GET", path, "127.0.0.1:7682", nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if csp == "" {
			t.Fatalf("GET %s: no Content-Security-Policy", path)
		}
		for _, want := range []string{"default-src 'self'", "object-src 'none'", "base-uri 'none'", "frame-ancestors 'self'",
			"connect-src 'self' ws://127.0.0.1:7682 wss://127.0.0.1:7682"} {
			if !strings.Contains(csp, want) {
				t.Errorf("GET %s: policy lacks %q: %s", path, want, csp)
			}
		}
		scriptSrc := regexp.MustCompile(`script-src [^;]*`).FindString(csp)
		if strings.Contains(scriptSrc, "unsafe-inline") || strings.Contains(scriptSrc, "unsafe-eval") {
			t.Fatalf("script-src must not allow inline or eval: %s", scriptSrc)
		}
		// Every inline script in the page as served must be allowed by hash, or the UI is dead.
		body := rec.Body.String()
		inline := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(body, -1)
		if len(inline) == 0 {
			t.Fatal("expected an inline script in the shell")
		}
		for _, m := range inline {
			sum := sha256.Sum256([]byte(m[1]))
			if h := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; !strings.Contains(scriptSrc, h) {
				t.Fatalf("inline script hash %s missing from %s", h, scriptSrc)
			}
		}
		// Inline event handlers would be blocked by the policy, so there must be none.
		if regexp.MustCompile(`\son[a-z]+\s*=\s*["']`).MatchString(body) {
			t.Fatalf("GET %s: page still contains an inline event handler attribute", path)
		}
	}

	// A hostile Host value is not echoed into the header.
	rec := guardDo(s, "GET", "/", "127.0.0.1:7682", nil, "")
	_ = rec
	if got := s.indexCSPFor(&http.Request{Host: "evil.example; script-src *"}); strings.Contains(got, "evil.example") {
		t.Fatalf("unvalidated host reached the policy: %s", got)
	}
}
