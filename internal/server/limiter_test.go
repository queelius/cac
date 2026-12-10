package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func authDo(s *Server, method, target string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Host = "127.0.0.1:7682"
	req.RemoteAddr = "203.0.113.7:40000"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func lockOut(t *testing.T, s *Server) {
	t.Helper()
	for i := 0; i < 10; i++ {
		rec := authDo(s, "GET", "/api/presets", map[string]string{"Authorization": "Bearer wrong"}, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad guess %d: got %d", i, rec.Code)
		}
	}
	if rec := authDo(s, "GET", "/api/presets", map[string]string{"Authorization": "Bearer wrong"}, ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("11th bad guess: got %d, want 429", rec.Code)
	}
}

func TestLockoutDoesNotHitValidCredentialsWithStrongToken(t *testing.T) {
	s := newGuardServer(t, strongToken)
	login := authDo(s, "POST", "/api/auth/login", nil, `{"token":"`+strongToken+`"}`)
	if login.Code != http.StatusOK {
		t.Fatalf("login: %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0]

	lockOut(t, s)

	// Same address as the attacker (think: everyone arrives through one tunnel).
	if rec := authDo(s, "GET", "/api/presets", map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}, ""); rec.Code != http.StatusOK {
		t.Fatalf("valid session cookie during lockout: got %d", rec.Code)
	}
	if rec := authDo(s, "GET", "/api/presets", map[string]string{"Authorization": "Bearer " + strongToken}, ""); rec.Code != http.StatusOK {
		t.Fatalf("valid strong bearer during lockout: got %d", rec.Code)
	}
	// Failures are still throttled.
	if rec := authDo(s, "POST", "/api/auth/login", nil, `{"token":"nope"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("bad login during lockout: got %d, want 429", rec.Code)
	}
	if rec := authDo(s, "POST", "/api/auth/login", nil, `{"token":"`+strongToken+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid login during lockout: got %d", rec.Code)
	}
}

func TestLockoutStillStopsGuessingOfShortTokens(t *testing.T) {
	s := newGuardServer(t, "hunter2")
	login := authDo(s, "POST", "/api/auth/login", nil, `{"token":"hunter2"}`)
	cookie := login.Result().Cookies()[0]
	lockOut(t, s)

	// A correct guess of a short token is NOT revealed while the address is locked out.
	if rec := authDo(s, "GET", "/api/presets", map[string]string{"Authorization": "Bearer hunter2"}, ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("short-token bearer during lockout: got %d, want 429", rec.Code)
	}
	if rec := authDo(s, "POST", "/api/auth/login", nil, `{"token":"hunter2"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("short-token login during lockout: got %d, want 429", rec.Code)
	}
	// An existing browser session keeps working.
	if rec := authDo(s, "GET", "/api/presets", map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}, ""); rec.Code != http.StatusOK {
		t.Fatalf("session cookie during lockout: got %d", rec.Code)
	}
}

func TestClientIPUsesTheProxysOwnForwardedEntry(t *testing.T) {
	s := newGuardServer(t, strongToken)
	s.Cfg.TrustProxy = true
	// The client rotates the left-most entry on every guess; the proxy appends the real one.
	for i := 0; i < 10; i++ {
		authDo(s, "GET", "/api/presets", map[string]string{
			"Authorization":   "Bearer wrong",
			"X-Forwarded-For": "10.0.0." + string(rune('0'+i)) + ", 198.51.100.9",
		}, "")
	}
	rec := authDo(s, "GET", "/api/presets", map[string]string{
		"Authorization":   "Bearer wrong",
		"X-Forwarded-For": "10.9.9.9, 198.51.100.9",
	}, "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rotating X-Forwarded-For bypassed the limiter: got %d, want 429", rec.Code)
	}
}
