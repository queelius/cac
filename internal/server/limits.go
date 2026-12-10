package server

import (
	"io"
	"net/http"
	"sync"
	"time"
)

// Limits that keep one client, or one bug in a client, from exhausting the machine. They are
// deliberately generous: ordinary use never comes near them.
const (
	// wsMaxMessage caps one WebSocket message (keystrokes, a paste, or a resize). Without a
	// cap the WebSocket library buffers a whole frame of any size before handing it over.
	wsMaxMessage = 1 << 20
	// wsPingEvery and wsPongWait detect browsers that vanished without closing the socket, so
	// the attached tmux client and its PTY are released.
	wsPingEvery = 30 * time.Second
	wsPongWait  = 75 * time.Second
	// maxPTYDim bounds a requested terminal size; tmux allocates per cell.
	maxPTYDim = 1000
	// maxAttaches is how many terminal attachments may be open at once (each is a PTY, a tmux
	// client process and three goroutines).
	maxAttaches = 64
	// maxWaiters is how many long-poll /wait calls may run at once (each lists every pane on
	// the tmux server about once a second for up to ten minutes).
	maxWaiters = 16
	// defaultBodyReadTimeout bounds how long a client may take to send a request body;
	// uploadBodyReadTimeout is the same for a 20 MB image on a slow link.
	defaultBodyReadTimeout = 30 * time.Second
	uploadBodyReadTimeout  = 5 * time.Minute
)

// withBodyDeadline gives the client a bounded time to deliver a request body. The standard
// server only limits the header read (ReadHeaderTimeout); a body that trickles in forever holds
// a connection and a goroutine. A server-wide ReadTimeout is not used because it would also cut
// off the long-lived /api/events and /wait responses.
func (s *Server) withBodyDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		d := s.bodyReadTimeout
		if d <= 0 {
			d = defaultBodyReadTimeout
		}
		if r.URL.Path == "/api/upload" && d < uploadBodyReadTimeout && s.bodyReadTimeout <= 0 {
			d = uploadBodyReadTimeout
		}
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(d)); err == nil {
			// Lift the deadline as soon as the body is complete, so it cannot fire in the
			// middle of a slow handler (a compile, a long poll).
			r.Body = &deadlineBody{ReadCloser: r.Body, clear: func() { _ = rc.SetReadDeadline(time.Time{}) }}
		}
		next.ServeHTTP(w, r)
	})
}

// deadlineBody lifts the read deadline once the whole body has arrived. It must not lift it on a
// timeout or on Close: the server drains what is left of an unread body after the handler
// returns, and that drain has to stay bounded too.
type deadlineBody struct {
	io.ReadCloser
	once  sync.Once
	clear func()
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(b.clear)
	}
	return n, err
}
