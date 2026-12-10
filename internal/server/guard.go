package server

import (
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// withRequestGuard blocks the two browser-borne attacks on a loopback service:
//
//   - Cross-site request forgery: any web page the user visits can send
//     requests to http://127.0.0.1:<port>. Without a token there is no
//     credential to withhold, so the request itself has to be refused.
//   - DNS rebinding: a page on attacker.example re-points its own name at
//     127.0.0.1 and then talks to this server "same-origin". The only tell is
//     the Host header, which still carries the attacker's name.
//
// The checks are cheap and apply whether or not a token is configured.
func (s *Server) withRequestGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostAllowed(r) {
			writeJSONError(w, http.StatusForbidden, "host not allowed: open ntmux by IP address or localhost, or add the name to allowed_hosts")
			return
		}
		unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
		if unsafe || guardedPath(r.URL.Path) {
			if s.isCrossSite(r) {
				writeJSONError(w, http.StatusForbidden, "cross-site request refused")
				return
			}
		}
		if unsafe && r.ContentLength != 0 && !bodyTypeAllowed(r) {
			writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// guardedPath reports whether a GET to this path returns private data or has
// side effects. Page and asset routes stay reachable by cross-site navigation
// (a link or bookmark to the UI must keep working).
func guardedPath(p string) bool {
	return strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ws/") || p == "/llms.txt"
}

// hostAllowed is the DNS-rebinding check. With a token configured the session
// cookie is scoped to the real host name and a rebinding page has no
// credential, so reverse-proxy deployments with arbitrary host names keep
// working. Without a token the Host header must be an IP literal, localhost,
// the configured listen host, or a name listed in allowed_hosts /
// allowed_origins.
func (s *Server) hostAllowed(r *http.Request) bool {
	if s.Cfg.Token != "" {
		return true
	}
	h := hostOnly(r.Host)
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") || net.ParseIP(h) != nil {
		return true
	}
	if lh := hostOnly(s.Cfg.Listen); lh != "" && strings.EqualFold(lh, h) {
		return true
	}
	for _, a := range s.Cfg.AllowedHosts {
		if strings.EqualFold(strings.TrimSpace(a), h) {
			return true
		}
	}
	for _, o := range s.Cfg.AllowedOrigins {
		if u, err := url.Parse(strings.TrimSpace(o)); err == nil && strings.EqualFold(u.Hostname(), h) {
			return true
		}
	}
	return false
}

func hostOnly(hostport string) string {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = hostport
	}
	return strings.Trim(h, "[]")
}

// isCrossSite reports whether a browser marked the request as coming from
// another origin. Non-browser clients (curl, scripts, agents) send neither
// header and pass.
func (s *Server) isCrossSite(r *http.Request) bool {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		return !s.originAllowed(r, origin)
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
	case "cross-site", "same-site":
		// same-site still means another origin (for example another port on
		// localhost), so it is refused too.
		return true
	}
	return false
}

// originAllowed accepts an Origin that names this server (its Host header, or
// X-Forwarded-Host behind a trusted proxy) or one listed in allowed_origins.
func (s *Server) originAllowed(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false // includes the opaque origin "null"
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if s.Cfg.TrustProxy {
		if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fh != "" && strings.EqualFold(u.Host, fh) {
			return true
		}
	}
	for _, allowed := range s.Cfg.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(strings.TrimSpace(allowed), "/"), origin) {
			return true
		}
	}
	return false
}

// bodyTypeAllowed requires application/json on request bodies. A cross-site
// page can only send text/plain, form-urlencoded or multipart bodies without a
// CORS preflight, and this server answers no preflight, so JSON-only bodies
// cannot be forged from another origin even by a browser that sends neither
// Origin nor Sec-Fetch-Site. Uploads carry image or multipart bodies and are
// covered by the Origin check above.
func bodyTypeAllowed(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return false
	}
	if r.URL.Path == "/api/upload" {
		return mt == "multipart/form-data" || strings.HasPrefix(mt, "image/")
	}
	return mt == "application/json"
}
