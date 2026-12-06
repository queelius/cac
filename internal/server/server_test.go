package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/queelius/cac/internal/config"
	"github.com/queelius/cac/internal/meta"
	"github.com/queelius/cac/internal/tmux"
)

func setupTestServer(t *testing.T, token string) (*httptest.Server, *tmux.Client) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}

	sock := fmt.Sprintf("cac-srv-%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	cfg := config.Default()
	cfg.Socket = sock
	cfg.Token = token
	cfg.TmuxConf = t.TempDir() + "/tmux.conf"

	runner := tmux.NewExecRunner(cfg, false)
	client := tmux.NewClient(cfg, runner)
	client.Meta = meta.Open(t.TempDir() + "/meta.json")
	srv := New(cfg, client)
	ts := httptest.NewServer(srv.Handler())

	t.Cleanup(func() {
		ts.Close()
		_, _, _ = runner.Run(context.Background(), "local", nil, "kill-server")
	})
	return ts, client
}

func TestHTTPAPIAndAuthAndWebSocketPTY(t *testing.T) {
	const tok = "test-secret-token"
	ts, client := setupTestServer(t, tok)

	// Public UI and health work without auth.
	resp, err := http.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET / failed: resp=%v err=%v", resp, err)
	}
	htmlBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(htmlBody), "cac") {
		t.Fatal("expected embedded web UI HTML")
	}

	// API rejects missing token.
	resp, err = http.Get(ts.URL + "/api/sessions")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %v err=%v", resp, err)
	}
	resp.Body.Close()

	doJSON := func(method, path string, body any) (*http.Response, map[string]any) {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		return res, out
	}

	// /llms.txt works with auth.
	req, _ := http.NewRequest("GET", ts.URL+"/llms.txt", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	llmRes, err := http.DefaultClient.Do(req)
	if err != nil || llmRes.StatusCode != 200 {
		t.Fatalf("GET /llms.txt failed: %v %v", llmRes, err)
	}
	llmTxt, _ := io.ReadAll(llmRes.Body)
	llmRes.Body.Close()
	if !strings.Contains(string(llmTxt), "/api/sessions") {
		t.Fatal("expected API documentation in /llms.txt")
	}

	// Create session via POST /api/sessions.
	res, data := doJSON("POST", "/api/sessions", map[string]any{
		"name": "api-demo",
		"cmd":  []string{"/bin/sh"},
		"cwd":  t.TempDir(),
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %v", res.StatusCode, data)
	}

	// Send command via POST /api/sessions/api-demo/send.
	res, _ = doJSON("POST", "/api/sessions/api-demo/send", map[string]any{
		"text":  "echo HTTP_API_MARKER_99",
		"enter": true,
	})
	if res.StatusCode != 200 {
		t.Fatalf("send failed: %d", res.StatusCode)
	}

	// Read screen via GET /api/sessions/api-demo/screen.
	var screenText string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		_, scr := doJSON("GET", "/api/sessions/api-demo/screen?lines=40", nil)
		screenText, _ = scr["text"].(string)
		if strings.Contains(screenText, "HTTP_API_MARKER_99") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(screenText, "HTTP_API_MARKER_99") {
		t.Fatalf("marker missing from /screen: %q", screenText)
	}

	// Test SSE /api/events delivers an initial sessions snapshot.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, "GET", ts.URL+"/api/events?token="+tok, nil)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseRes.StatusCode != 200 {
		t.Fatalf("SSE connect failed: %v %v", sseRes, err)
	}
	sc := bufio.NewScanner(sseRes.Body)
	gotEvent := false
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "data: ") && strings.Contains(sc.Text(), "api-demo") {
			gotEvent = true
			break
		}
	}
	sseRes.Body.Close()
	if !gotEvent {
		t.Fatal("did not receive expected SSE sessions event")
	}

	// Test real WebSocket PTY attach, resize, interactive I/O, and detach preservation!
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/ws/sessions/api-demo?cols=100&rows=30&token=" + tok
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial failed: %v", err)
	}

	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":110,"rows":34}`)); err != nil {
		t.Fatalf("WS resize write failed: %v", err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, []byte("echo WS_PTY_LIVE_OK\r")); err != nil {
		t.Fatalf("WS input write failed: %v", err)
	}

	var received strings.Builder
	_ = ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		_, msg, err := ws.ReadMessage()
		if err != nil {
			break
		}
		received.Write(msg)
		if strings.Contains(received.String(), "WS_PTY_LIVE_OK") {
			break
		}
	}
	ws.Close()

	if !strings.Contains(received.String(), "WS_PTY_LIVE_OK") {
		t.Fatalf("expected WS_PTY_LIVE_OK from PTY WebSocket, got: %q", received.String())
	}

	// Verify closing the WebSocket detached cleanly WITHOUT killing the tmux session.
	time.Sleep(150 * time.Millisecond)
	if _, err := client.GetSession(context.Background(), tmux.ParseRef("api-demo")); err != nil {
		t.Fatalf("session should remain alive after WS close: %v", err)
	}

	// Verify /api/health and /api/presets.
	res, health := doJSON("GET", "/api/health", nil)
	if res.StatusCode != 200 || health["auth_required"] != true {
		t.Fatalf("unexpected health: %d %v", res.StatusCode, health)
	}
	res, presets := doJSON("GET", "/api/presets", nil)
	if res.StatusCode != 200 || presets["presets"] == nil {
		t.Fatalf("unexpected presets: %d %v", res.StatusCode, presets)
	}

	// Set status -> waiting and verify /wait matches immediately, then /restart.
	res, _ = doJSON("POST", "/api/sessions/api-demo/status", map[string]any{"status": "waiting"})
	if res.StatusCode != 200 {
		t.Fatalf("set status failed: %d", res.StatusCode)
	}
	res, waitOut := doJSON("POST", "/api/sessions/api-demo/wait", map[string]any{
		"for":         []string{"waiting"},
		"timeout_sec": 3,
	})
	if res.StatusCode != 200 || waitOut["matched"] != true {
		t.Fatalf("wait failed: %d %v", res.StatusCode, waitOut)
	}
	res, _ = doJSON("POST", "/api/sessions/api-demo/restart", nil)
	if res.StatusCode != 200 {
		t.Fatalf("restart failed: %d", res.StatusCode)
	}

	// Missing session returns 404.
	res, _ = doJSON("GET", "/api/sessions/nonexistent", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent session, got %d", res.StatusCode)
	}

	// Pin via POST /api/sessions/api-demo/pin and verify session.pinned == true.
	res, pinData := doJSON("POST", "/api/sessions/api-demo/pin", map[string]any{"pinned": true})
	if res.StatusCode != 200 || pinData["pinned"] != true {
		t.Fatalf("pin failed: %d %v", res.StatusCode, pinData)
	}
	res, gotSess := doJSON("GET", "/api/sessions/api-demo", nil)
	if res.StatusCode != 200 || gotSess["session"].(map[string]any)["pinned"] != true {
		t.Fatalf("expected pinned=true on session, got %v", gotSess)
	}

	// Set note via POST /api/sessions/api-demo/note and verify session.note.
	res, noteData := doJSON("POST", "/api/sessions/api-demo/note", map[string]any{"note": "tracking auth bug"})
	if res.StatusCode != 200 || noteData["note"] != "tracking auth bug" {
		t.Fatalf("note failed: %d %v", res.StatusCode, noteData)
	}
	res, gotSess2 := doJSON("GET", "/api/sessions/api-demo", nil)
	if res.StatusCode != 200 || gotSess2["session"].(map[string]any)["note"] != "tracking auth bug" {
		t.Fatalf("expected note on session, got %v", gotSess2)
	}

	// Verify /api/themes, /tags, /project, and image upload + /api/file serving.
	res, thData := doJSON("GET", "/api/themes", nil)
	if res.StatusCode != 200 || thData["themes"] == nil {
		t.Fatalf("GET /api/themes failed: %d %v", res.StatusCode, thData)
	}
	res, tagData := doJSON("POST", "/api/sessions/api-demo/tags", map[string]any{"tags": []string{"math", "lean"}})
	if res.StatusCode != 200 || tagData["tags"] == nil {
		t.Fatalf("POST /tags failed: %d %v", res.StatusCode, tagData)
	}
	res, projData := doJSON("POST", "/api/sessions/api-demo/project", map[string]any{"project": "demo-proj"})
	if res.StatusCode != 200 || projData["project"] != "demo-proj" {
		t.Fatalf("POST /project failed: %d %v", res.StatusCode, projData)
	}

	// Upload a tiny PNG and fetch it back via /api/file.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	upReq, _ := http.NewRequest("POST", ts.URL+"/api/upload", bytes.NewReader(pngBytes))
	upReq.Header.Set("Authorization", "Bearer "+tok)
	upReq.Header.Set("Content-Type", "image/png")
	upRes, err := http.DefaultClient.Do(upReq)
	if err != nil || upRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/upload failed: resp=%v err=%v", upRes, err)
	}
	var upOut map[string]any
	_ = json.NewDecoder(upRes.Body).Decode(&upOut)
	upRes.Body.Close()
	imgPath, _ := upOut["path"].(string)
	t.Cleanup(func() { _ = os.Remove(imgPath) })
	imgReq, _ := http.NewRequest("GET", ts.URL+"/api/file?path="+imgPath, nil)
	imgReq.Header.Set("Authorization", "Bearer "+tok)
	imgRes, err := http.DefaultClient.Do(imgReq)
	if err != nil || imgRes.StatusCode != 200 {
		t.Fatalf("GET /api/file failed: resp=%v err=%v", imgRes, err)
	}
	imgRes.Body.Close()

	// Rename via POST /api/sessions/api-demo/rename -> api-renamed.
	res, renData := doJSON("POST", "/api/sessions/api-demo/rename", map[string]any{"name": "api-renamed"})
	if res.StatusCode != 200 || renData["session"] == nil {
		t.Fatalf("rename failed: %d %v", res.StatusCode, renData)
	}

	// Delete renamed session via DELETE /api/sessions/api-renamed.
	res, _ = doJSON("DELETE", "/api/sessions/api-renamed", nil)
	if res.StatusCode != 200 {
		t.Fatalf("delete failed: %d", res.StatusCode)
	}
}
