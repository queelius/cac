package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
	"github.com/queelius/ntmux/internal/tmux"
)

type wsControlMsg struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func (s *Server) handleWSAttach(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ref := tmux.ParseRef(id)

	if !s.attachSlots.acquire() {
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusServiceUnavailable, "too many open terminal attachments")
		return
	}
	defer s.attachSlots.release()

	// Verify session exists before upgrading so callers get a clear 404 on bad IDs.
	// has-session is one cheap tmux call; GetSession would list and capture every pane.
	if err := s.Client.HasSession(r.Context(), ref); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}

	cols := parseUint16Query(r, "cols", 120)
	rows := parseUint16Query(r, "rows", 36)

	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin:     s.checkWSOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20) // 1 MiB cap per WebSocket message
	_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})

	cmd, _ := s.Client.Runner.AttachCommand(ref.Host, ref.Name, false)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("\r\n[ntmux] failed to attach PTY: "+err.Error()+"\r\n"))
		return
	}

	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			_ = ptmx.Close()
			if cmd.Process != nil {
				done := make(chan struct{})
				go func() {
					_ = cmd.Wait()
					close(done)
				}()
				select {
				case <-done:
				case <-time.After(250 * time.Millisecond):
					_ = cmd.Process.Kill()
					<-done
				}
			}
		})
	}
	defer cleanup()

	var wsWriteMu sync.Mutex
	writeWS := func(msgType int, data []byte) error {
		wsWriteMu.Lock()
		defer wsWriteMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(msgType, data)
	}

	doneCh := make(chan struct{})

	// Keepalive: a browser that is still there answers each ping, which pushes the read
	// deadline forward. One that disappeared without closing lets the deadline pass, the read
	// loop below ends, and the PTY and tmux client are released.
	go func() {
		t := time.NewTicker(wsPingEvery)
		defer t.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-t.C:
				if writeWS(websocket.PingMessage, nil) != nil {
					return
				}
			}
		}
	}()

	// PTY -> WebSocket with micro-coalescing (up to 5ms / 32KB) so full-screen TUI repaints
	// arrive in a single atomic WebSocket frame instead of blinking mid-clear.
	go func() {
		defer close(doneCh)
		type readChunk struct {
			data []byte
			err  error
		}
		chunks := make(chan readChunk, 16)
		go func() {
			defer close(chunks)
			buf := make([]byte, 8192)
			for {
				n, err := ptmx.Read(buf)
				if n > 0 {
					cp := make([]byte, n)
					copy(cp, buf[:n])
					select {
					case chunks <- readChunk{data: cp}:
					case <-doneCh:
						return
					}
				}
				if err != nil {
					select {
					case chunks <- readChunk{err: err}:
					case <-doneCh:
					}
					return
				}
			}
		}()

		const maxCoalesce = 32 * 1024
		const coalesceWindow = 5 * time.Millisecond
		var pending []byte
		timer := time.NewTimer(coalesceWindow)
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timerActive := false

		flush := func() bool {
			if len(pending) == 0 {
				return true
			}
			err := writeWS(websocket.BinaryMessage, pending)
			pending = pending[:0]
			return err == nil
		}

		for {
			select {
			case ch, ok := <-chunks:
				if !ok {
					flush()
					return
				}
				if len(ch.data) > 0 {
					pending = append(pending, ch.data...)
					if len(pending) >= maxCoalesce {
						if timerActive {
							timer.Stop()
							timerActive = false
						}
						if !flush() {
							return
						}
					} else if !timerActive {
						timer.Reset(coalesceWindow)
						timerActive = true
					}
				}
				if ch.err != nil {
					if timerActive {
						timer.Stop()
						timerActive = false
					}
					flush()
					if ch.err != io.EOF {
						_ = writeWS(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "session detached"))
					}
					return
				}
			case <-timer.C:
				timerActive = false
				if !flush() {
					return
				}
			}
		}
	}()

	// WebSocket -> PTY
	go func() {
		defer cleanup()
		for {
			msgType, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
			if msgType == websocket.TextMessage && len(data) > 0 && data[0] == '{' {
				var ctrl wsControlMsg
				if json.Unmarshal(data, &ctrl) == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
					if ctrl.Cols > maxPTYDim || ctrl.Rows > maxPTYDim {
						continue
					}
					_ = pty.Setsize(ptmx, &pty.Winsize{Cols: ctrl.Cols, Rows: ctrl.Rows})
					continue
				}
			}
			if len(data) > 0 {
				if _, werr := ptmx.Write(data); werr != nil {
					return
				}
			}
		}
	}()

	<-doneCh
}

func parseUint16Query(r *http.Request, key string, fallback uint16) uint16 {
	v := r.URL.Query().Get(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 10 || n > 500 {
		return fallback
	}
	return uint16(n)
}
