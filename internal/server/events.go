package server

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	// sseEventInterval is how often the hub polls tmux while anyone is listening.
	sseEventInterval = 3 * time.Second
	// sseKeepalive keeps idle proxies from closing the stream.
	sseKeepalive = 30 * time.Second
)

// snapshotMsg is one published sessions snapshot. sig ignores ticking fields, so
// an unchanged sig means subscribers already have equivalent data.
type snapshotMsg struct {
	payload string
	sig     string
}

// eventHub runs one shared polling loop for all SSE subscribers. It starts with the
// first subscriber and stops with the last, so an idle server polls nothing, and N
// open tabs cost one poll per interval instead of N.
type eventHub struct {
	poll     func() snapshotMsg
	interval time.Duration
	kickCh   chan struct{}

	mu   sync.Mutex
	subs map[chan snapshotMsg]struct{}
	last snapshotMsg
	stop chan struct{} // non-nil while the polling loop runs
}

func newEventHub(poll func() snapshotMsg, interval time.Duration) *eventHub {
	return &eventHub{
		poll:     poll,
		interval: interval,
		kickCh:   make(chan struct{}, 1),
		subs:     map[chan snapshotMsg]struct{}{},
	}
}

// subscribe registers a listener. Each channel holds at most the latest snapshot,
// so a slow client skips stale ones instead of stalling the hub.
func (h *eventHub) subscribe() (<-chan snapshotMsg, func()) {
	ch := make(chan snapshotMsg, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	if h.stop == nil {
		h.stop = make(chan struct{})
		go h.run(h.stop)
	}
	h.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, ch)
			if len(h.subs) == 0 && h.stop != nil {
				close(h.stop)
				h.stop = nil
			}
			h.mu.Unlock()
		})
	}
}

// kick asks the loop to poll now (e.g. right after a mutation) instead of waiting a tick.
func (h *eventHub) kick() {
	select {
	case h.kickCh <- struct{}{}:
	default:
	}
}

func (h *eventHub) running() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stop != nil
}

func (h *eventHub) run(stop <-chan struct{}) {
	t := time.NewTicker(h.interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		case <-h.kickCh:
		}
		h.publish(h.poll())
	}
}

func (h *eventHub) publish(m snapshotMsg) {
	if m.payload == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if m.sig == h.last.sig {
		return
	}
	h.last = m
	for ch := range h.subs {
		select {
		case ch <- m:
		default: // replace the unread stale snapshot with this one
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- m:
			default:
			}
		}
	}
}

func (s *Server) pollSnapshot() snapshotMsg {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, sg := s.snapshotJSON(ctx)
	return snapshotMsg{payload: p, sig: sg}
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Subscribe before the initial send so no update between the two is lost.
	updates, unsubscribe := s.events.subscribe()
	defer unsubscribe()

	lastSig := ""
	send := func(m snapshotMsg) {
		if m.payload == "" || m.sig == lastSig {
			return
		}
		_, _ = fmt.Fprintf(w, "event: sessions\ndata: %s\n\n", m.payload)
		flusher.Flush()
		lastSig = m.sig
	}
	p, sg := s.snapshotJSON(r.Context())
	send(snapshotMsg{payload: p, sig: sg})

	keepalive := time.NewTicker(sseKeepalive)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-updates:
			send(m)
		case <-keepalive.C:
			_, _ = fmt.Fprintf(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}
