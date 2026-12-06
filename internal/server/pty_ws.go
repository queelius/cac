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
	"github.com/queelius/cac/internal/tmux"
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin: func(r *http.Request) bool {
		// Allow local/Tailscale/SSH-tunneled browser origins; auth is enforced by bearer token if configured.
		return true
	},
}

type wsControlMsg struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func (s *Server) handleWSAttach(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ref := tmux.ParseRef(id)

	// Verify session exists before upgrading so callers get a clear 404 on bad IDs.
	if _, err := s.Client.GetSession(r.Context(), ref); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}

	cols := parseUint16Query(r, "cols", 120)
	rows := parseUint16Query(r, "rows", 36)

	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	cmd, _ := s.Client.Runner.AttachCommand(ref.Host, ref.Name, false)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("\r\n[cac] failed to attach PTY: "+err.Error()+"\r\n"))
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

	// PTY -> WebSocket
	go func() {
		defer close(doneCh)
		buf := make([]byte, 8192)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if werr := writeWS(websocket.BinaryMessage, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					_ = writeWS(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "session detached"))
				}
				return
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
			if msgType == websocket.TextMessage && len(data) > 0 && data[0] == '{' {
				var ctrl wsControlMsg
				if json.Unmarshal(data, &ctrl) == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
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
