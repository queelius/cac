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

// clientIP returns the address failed logins are counted against.
//
// Behind a trusted reverse proxy the address is the LAST entry of X-Forwarded-For: that is the
// one the proxy itself appended. Earlier entries are whatever the client sent, so using the
// first one let a client pick a fresh "address" for every guess and never be throttled.
func (s *Server) clientIP(r *http.Request) string {
	if s.Cfg.TrustProxy {
		if vals := r.Header.Values("X-Forwarded-For"); len(vals) > 0 {
			parts := strings.Split(vals[len(vals)-1], ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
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

// unguessableTokenLen is the token length from which guessing is not a realistic attack
// (`ntmux token` prints 64 hex characters). The lockout exists to slow the guessing of short
// tokens; for a long one it only helps whoever wants to lock the owner out.
const unguessableTokenLen = 32

func (s *Server) hasValidCookie(r *http.Request) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.expectedCookieValue())) == 1
}

func (s *Server) hasValidBearer(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	return s.tokenMatches(strings.TrimPrefix(auth, "Bearer "))
}

func (s *Server) tokenMatches(tok string) bool {
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.Cfg.Token)) == 1
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if s.Cfg.Token == "" {
		return true
	}
	// 1. Authorization: Bearer <token> (for curl, scripts, and agentic LLMs)
	// 2. HttpOnly SameSite=Strict session cookie (for browsers — zero ?token= URL leaks!)
	return s.hasValidBearer(r) || s.hasValidCookie(r)
}

// guessAllowed reports whether a token guess from ip may be checked right now. While an address
// is locked out, guesses are refused unchecked, unless the configured token is too long to guess.
func (s *Server) guessAllowed(ip string, now time.Time) (bool, time.Duration) {
	blocked, retry := s.limiter.isBlocked(ip, now)
	if blocked && len(s.Cfg.Token) < unguessableTokenLen {
		return false, retry
	}
	return true, retry
}

// authenticate lets a request through when it carries a valid session cookie or bearer token,
// and answers 401 or 429 itself otherwise.
//
// The old order was: locked-out address first, credentials second. Behind a tunnel or reverse
// proxy every visitor shares one address, so ten bad guesses from anyone locked the owner out
// of a working session for five minutes, and kept doing so for as long as the guesses came.
// Now a session cookie is always honoured (it is a 256-bit HMAC, guessing it is not an attack),
// and the lockout only applies to requests that fail.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) bool {
	if s.hasValidCookie(r) {
		return true
	}
	ip := s.clientIP(r)
	now := time.Now()
	allowed, retry := s.guessAllowed(ip, now)
	if allowed && s.hasValidBearer(r) {
		return true
	}
	if blocked, _ := s.limiter.isBlocked(ip, now); blocked {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(retry.Seconds())))
		writeJSONError(w, http.StatusTooManyRequests, "too many failed auth attempts; try again later")
		return false
	}
	if r.Header.Get("Authorization") != "" {
		s.limiter.recordFail(ip, now)
	}
	writeJSONError(w, http.StatusUnauthorized, "unauthorized: login or provide Authorization: Bearer <token>")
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
		// Other origins may not embed or read these responses (images, PDFs, JSON).
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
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
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	allowed, retry := s.guessAllowed(ip, now)
	if !allowed || !s.tokenMatches(req.Token) {
		if blocked, _ := s.limiter.isBlocked(ip, now); blocked {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(retry.Seconds())))
			writeJSONError(w, http.StatusTooManyRequests, "too many failed attempts; try again later")
			return
		}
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
