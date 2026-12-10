package server

import (
	"context"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

// Same-user check for token-less loopback servers.
//
// "Bound to 127.0.0.1" keeps other machines out, not other people: every account on the same
// machine can open http://127.0.0.1:7682 and, with no token set, drive this user's shells. On a
// laptop that is nobody; on a shared login node or lab server it is everyone. When no token is
// configured, ntmux therefore only answers loopback connections made by the same account (or by
// root, who can already do anything). Port forwards (ssh -L) and tunnels started by the same
// account keep working, because the connecting process is theirs.

type peerVerdictKey struct{}

type peerVerdict struct {
	checked bool
	allowed bool
	uid     int
}

// peerCheck holds the verdict for one connection. The lookup runs when the connection's first
// request arrives, in that connection's own goroutine, so the accept loop never waits on /proc.
type peerCheck struct {
	once sync.Once
	conn net.Conn // nil when the verdict was supplied directly
	v    peerVerdict
}

func (p *peerCheck) verdict() peerVerdict {
	p.once.Do(func() {
		if p.conn != nil {
			p.v = lookupPeer(p.conn)
		}
	})
	return p.v
}

// EnableSameUserOnly turns the check on if this system can tell who owns a loopback
// connection. It proves that first by looking up a connection to itself. The result says
// whether the check is now active.
func (s *Server) EnableSameUserOnly() bool {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return false
	}
	defer ln.Close()
	done := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		done <- c
	}()
	client, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		return false
	}
	defer client.Close()
	var srvConn net.Conn
	select {
	case srvConn = <-done:
	case <-time.After(2 * time.Second):
		return false
	}
	if srvConn == nil {
		return false
	}
	defer srvConn.Close()
	v := lookupPeer(srvConn)
	if !v.checked || v.uid != os.Getuid() {
		return false
	}
	s.sameUserOnly = true
	return true
}

func lookupPeer(c net.Conn) peerVerdict {
	remote, ok1 := c.RemoteAddr().(*net.TCPAddr)
	local, ok2 := c.LocalAddr().(*net.TCPAddr)
	if !ok1 || !ok2 || !remote.IP.IsLoopback() {
		return peerVerdict{}
	}
	for attempt := 0; attempt < 3; attempt++ {
		if uid, ok := loopbackPeerUID(remote, local); ok {
			return peerVerdict{checked: true, allowed: uid == os.Getuid() || uid == 0, uid: uid}
		}
		time.Sleep(5 * time.Millisecond)
	}
	// A loopback peer that the kernel does not list: refuse rather than guess.
	return peerVerdict{checked: true, allowed: false, uid: -1}
}

// ConnContext is installed as http.Server.ConnContext. It runs once per connection and only
// remembers the connection; see peerCheck for when the owner is looked up.
func (s *Server) ConnContext(ctx context.Context, c net.Conn) context.Context {
	if !s.sameUserOnly {
		return ctx
	}
	return context.WithValue(ctx, peerVerdictKey{}, &peerCheck{conn: c})
}

func (s *Server) withLocalPeerCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.sameUserOnly {
			if p, ok := r.Context().Value(peerVerdictKey{}).(*peerCheck); ok {
				if v := p.verdict(); v.checked && !v.allowed {
					writeJSONError(w, http.StatusForbidden, "this ntmux belongs to another account on this machine")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
