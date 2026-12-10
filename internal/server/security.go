package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const sessionCookieName = "ntmux_session"

// authLimiter tracks failed authentication attempts per client IP to block brute-force attacks.
type authLimiter struct {
	mu       sync.Mutex
	window   time.Duration
	maxFails int
	entries  map[string][]time.Time
}

func newAuthLimiter(maxFails int, window time.Duration) *authLimiter {
	return &authLimiter{
		window:   window,
		maxFails: maxFails,
		entries:  map[string][]time.Time{},
	}
}

func (l *authLimiter) isBlocked(ip string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	ts := l.pruneLocked(ip, cutoff)
	if len(ts) >= l.maxFails {
		retryAfter := l.window - now.Sub(ts[0])
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return true, retryAfter
	}
	return false, 0
}

func (l *authLimiter) recordFail(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	ts := l.pruneLocked(ip, cutoff)
	l.entries[ip] = append(ts, now)
	if len(l.entries) > 2048 {
		for k := range l.entries {
			if len(l.pruneLocked(k, cutoff)) == 0 {
				delete(l.entries, k)
			}
		}
	}
}

func (l *authLimiter) clear(ip string) {
	l.mu.Lock()
	delete(l.entries, ip)
	l.mu.Unlock()
}

func (l *authLimiter) pruneLocked(ip string, cutoff time.Time) []time.Time {
	ts := l.entries[ip]
	if len(ts) == 0 {
		return nil
	}
	i := 0
	for i < len(ts) && ts[i].Before(cutoff) {
		i++
	}
	if i > 0 {
		ts = append([]time.Time(nil), ts[i:]...)
	}
	if len(ts) == 0 {
		delete(l.entries, ip)
		return nil
	}
	l.entries[ip] = ts
	return ts
}

// IsLoopbackListen returns true if addr binds strictly to localhost/loopback.
func IsLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// GenerateToken returns a cryptographically random 32-byte hex token (256 bits of entropy).
func GenerateToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.Cfg.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
				return first
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if s.Cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	return false
}

// cookieValue derives an HMAC-SHA256 session cookie bound to the configured token and process secret.
// The raw bearer token is never stored in cookies or browser storage.
func (s *Server) expectedCookieValue() string {
	mac := hmac.New(sha256.New, s.cookieKey)
	mac.Write([]byte("ntmux-cookie-v1:"))
	mac.Write([]byte(s.Cfg.Token))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if s.Cfg.Token == "" {
		return true
	}
	// 1. Authorization: Bearer <token> (for curl, scripts, and agentic LLMs)
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		tok := strings.TrimPrefix(auth, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.Cfg.Token)) == 1 {
			return true
		}
	}
	// 2. HttpOnly SameSite=Strict session cookie (for browsers — zero ?token= URL leaks!)
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.expectedCookieValue())) == 1 {
			return true
		}
	}
	return false
}

// checkWSOrigin enforces strict Same-Origin (scheme + host) on WebSocket upgrades and
// browser state-changing requests to prevent CSWSH and cross-origin CSRF.
func (s *Server) checkWSOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Non-browser clients (Go/Python/curl) do not send Origin.
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	wantScheme := "http"
	if s.isHTTPS(r) {
		wantScheme = "https"
	}
	if strings.EqualFold(u.Scheme, wantScheme) && strings.EqualFold(u.Host, r.Host) {
		return true
	}
	for _, allowed := range s.Cfg.AllowedOrigins {
		if strings.EqualFold(strings.TrimSpace(allowed), origin) {
			return true
		}
	}
	return false
}

// checkMutationOrigin protects cookie-authenticated state-changing requests from cross-origin CSRF.
func (s *Server) checkMutationOrigin(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	// Explicit Bearer-token requests are not vulnerable to ambient browser cookie CSRF.
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return true
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
		// Allow only if Origin is explicitly allowlisted.
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		for _, allowed := range s.Cfg.AllowedOrigins {
			if origin != "" && strings.EqualFold(strings.TrimSpace(allowed), origin) {
				return true
			}
		}
		return false
	}
	return s.checkWSOrigin(r)
}

// withSecurityHeaders wraps all responses with defensive HTTP headers.
func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if s.isHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.expectedCookieValue(),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.isHTTPS(r),
		MaxAge:   int((7 * 24 * time.Hour).Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.isHTTPS(r),
		MaxAge:   -1,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.Cfg.Token == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth_required": false})
		return
	}
	ip := s.clientIP(r)
	now := time.Now()
	if blocked, retry := s.limiter.isBlocked(ip, now); blocked {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(retry.Seconds())))
		writeJSONError(w, http.StatusTooManyRequests, "too many failed attempts; try again later")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.Cfg.Token)) != 1 {
		s.limiter.recordFail(ip, now)
		writeJSONError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	s.limiter.clear(ip)
	s.setSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
