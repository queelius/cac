package server

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/meta"
	"github.com/queelius/ntmux/internal/tmux"
)

func TestSlowRequestBodyIsCutOff(t *testing.T) {
	s := newGuardServer(t, strongToken)
	s.bodyReadTimeout = 300 * time.Millisecond
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	addr := strings.TrimPrefix(ts.URL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Promise 200 bytes of JSON, send 9, then stall.
	fmt.Fprintf(conn, "POST /api/auth/login HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 200\r\n\r\n{\"token\":", addr)

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("expected the server to answer the stalled request, got %v after %s", err, time.Since(start))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("stalled body: got %d, want 400", resp.StatusCode)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("server waited %s for a stalled body", time.Since(start))
	}
}

func TestAttachAndWaitAreCapped(t *testing.T) {
	s := newGuardServer(t, "")
	for i := 0; i < maxAttaches; i++ {
		if !s.attachSlots.acquire() {
			t.Fatal("could not fill attach slots")
		}
	}
	rec := guardDo(s, "GET", "/ws/sessions/x", "127.0.0.1:7682", map[string]string{
		"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
	}, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("attach beyond the cap: got %d, want 503", rec.Code)
	}

	for i := 0; i < maxWaiters; i++ {
		if !s.waitSlots.acquire() {
			t.Fatal("could not fill wait slots")
		}
	}
	rec = guardDo(s, "POST", "/api/sessions/x/wait", "127.0.0.1:7682", map[string]string{"Content-Type": "application/json"}, `{"timeout_sec":600}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("wait beyond the cap: got %d, want 429", rec.Code)
	}
}

func TestWebSocketRefusesOversizedMessages(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	ts, _ := setupTestServer(t, "")
	body := `{"name":"big","cmd":["/bin/sh"]}`
	res, err := http.Post(ts.URL+"/api/sessions", "application/json", strings.NewReader(body))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %v %v", res, err)
	}
	res.Body.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/sessions/big"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {ts.URL}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// A resize far beyond any real screen is ignored, not passed to the PTY.
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":60000,"rows":60000}`)); err != nil {
		t.Fatal(err)
	}
	// One message over the cap ends the connection with "message too big".
	if err := conn.WriteMessage(websocket.BinaryMessage, bytes.Repeat([]byte{'#'}, wsMaxMessage+1)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		if !websocket.IsCloseError(err, websocket.CloseMessageTooBig) {
			t.Fatalf("expected close 1009 (message too big), got %v", err)
		}
		break
	}
}

// A handler that runs longer than the body deadline must not be disturbed by it once the body
// has been read in full.
func TestBodyDeadlineDoesNotCutLongPolls(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sock := fmt.Sprintf("ntmux-lim-%d", time.Now().UnixNano()%1000000)
	cfg := config.Default()
	cfg.Socket = sock
	cfg.TmuxConf = t.TempDir() + "/tmux.conf"
	runner := tmux.NewExecRunner(cfg, false)
	client := tmux.NewClient(cfg, runner)
	client.Meta = meta.Open(t.TempDir() + "/meta.json")
	s := New(cfg, client)
	s.bodyReadTimeout = 200 * time.Millisecond
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		ts.Close()
		_, _, _ = runner.Run(context.Background(), "local", nil, "kill-server")
	})

	res, err := http.Post(ts.URL+"/api/sessions", "application/json", strings.NewReader(`{"name":"lp","cmd":["/bin/sh"]}`))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("create session: %v %v", res, err)
	}
	res.Body.Close()

	start := time.Now()
	res, err = http.Post(ts.URL+"/api/sessions/lp/wait", "application/json", strings.NewReader(`{"timeout_sec":2,"for":["done"],"screen":false}`))
	if err != nil {
		t.Fatalf("long poll failed after %s: %v", time.Since(start), err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("long poll: got %d", res.StatusCode)
	}
	if time.Since(start) < 1500*time.Millisecond {
		t.Fatalf("long poll returned after only %s; the body deadline cut it short", time.Since(start))
	}
}
