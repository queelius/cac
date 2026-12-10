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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/meta"
	"github.com/queelius/ntmux/internal/tmux"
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
	if !strings.Contains(string(htmlBody), "ntmux") {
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

	// Test SSE /api/events delivers an initial sessions snapshot (using HttpOnly cookie from /api/auth/login!).
	loginReq, _ := http.NewRequest("POST", ts.URL+"/api/auth/login", strings.NewReader(`{"token":"`+tok+`"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRes, err := http.DefaultClient.Do(loginReq)
	if err != nil || loginRes.StatusCode != 200 {
		t.Fatalf("POST /api/auth/login failed: %v %v", loginRes, err)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRes.Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	loginRes.Body.Close()
	if sessionCookie == nil || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict session cookie, got %+v", sessionCookie)
	}

	// Verify query-string ?token= is REJECTED (prevents token leakage in URLs/logs).
	qRes, err := http.Get(ts.URL + "/api/sessions?token=" + tok)
	if err != nil || qRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for query-string ?token=, got %v err=%v", qRes, err)
	}
	qRes.Body.Close()

	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, "GET", ts.URL+"/api/events", nil)
	sseReq.AddCookie(sessionCookie)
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

	// Test real WebSocket PTY attach with cookie auth, resize, interactive I/O, and detach preservation!
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/ws/sessions/api-demo?cols=100&rows=30"
	wsHeaders := http.Header{
		"Cookie": {sessionCookie.Name + "=" + sessionCookie.Value},
		"Origin": {ts.URL},
	}
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, wsHeaders)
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

	// Native tmux window & pane split API.
	res, winOut := doJSON("POST", "/api/sessions/api-demo/windows", map[string]any{"name": "aux", "cmd": []string{"/bin/sh"}})
	if res.StatusCode != http.StatusCreated || winOut["ok"] != true {
		t.Fatalf("POST /windows failed: %d %v", res.StatusCode, winOut)
	}
	res, splitOut := doJSON("POST", "/api/sessions/api-demo/split", map[string]any{"direction": "h", "cmd": []string{"/bin/sh"}})
	if res.StatusCode != http.StatusCreated || splitOut["ok"] != true {
		t.Fatalf("POST /split failed: %d %v", res.StatusCode, splitOut)
	}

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

func TestSecurityHardening(t *testing.T) {
	const tok = "super-secret-256bit-token"
	ts, client := setupTestServer(t, tok)

	// 1. Security headers present on responses; unauthenticated /api/health hides socket/hosts/version.
	resp, err := http.Get(ts.URL + "/api/health")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /api/health failed: %v %v", resp, err)
	}
	if resp.Header.Get("X-Frame-Options") != "SAMEORIGIN" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %+v", resp.Header)
	}
	var h map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&h)
	resp.Body.Close()
	if h["authenticated"] != false || h["socket"] != nil || h["hosts"] != nil {
		t.Fatalf("unauthenticated /api/health leaked internals: %+v", h)
	}

	// 2. /llms.txt requires auth when token is configured.
	lRes, err := http.Get(ts.URL + "/llms.txt")
	if err != nil || lRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /llms.txt, got %v %v", lRes, err)
	}
	lRes.Body.Close()

	// 3. Cross-Site WebSocket Hijacking (CSWSH): mismatched Origin must be rejected (403).
	if _, err := client.NewSession(context.Background(), tmux.NewOptions{Name: "sec", Cmd: []string{"/bin/sh"}, Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "/ws/sessions/sec"
	evilHeaders := http.Header{
		"Authorization": {"Bearer " + tok},
		"Origin":        {"https://evil.example.com"},
	}
	_, wsResp, err := websocket.DefaultDialer.Dial(wsURL, evilHeaders)
	if err == nil || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 CSWSH rejection for cross-origin WS, got resp=%v err=%v", wsResp, err)
	}

	// 4. /api/file rejects paths outside $HOME and /tmp, rejects non-images, and sandboxes SVG.
	reqBad, _ := http.NewRequest("GET", ts.URL+"/api/file?path=/etc/passwd", nil)
	reqBad.Header.Set("Authorization", "Bearer "+tok)
	badRes, _ := http.DefaultClient.Do(reqBad)
	if badRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on /etc/passwd, got %d", badRes.StatusCode)
	}
	badRes.Body.Close()

	svgPath := t.TempDir() + "/plot.svg"
	_ = os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644)
	reqSVG, _ := http.NewRequest("GET", ts.URL+"/api/file?path="+svgPath, nil)
	reqSVG.Header.Set("Authorization", "Bearer "+tok)
	svgRes, err := http.DefaultClient.Do(reqSVG)
	if err != nil || svgRes.StatusCode != 200 {
		t.Fatalf("GET /api/file svg failed: %v %v", svgRes, err)
	}
	if !strings.Contains(svgRes.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("expected sandbox CSP header on SVG, got %q", svgRes.Header.Get("Content-Security-Policy"))
	}
	svgRes.Body.Close()

	// 4b. /api/files lists workspace PDFs & Markdown, and /api/file serves PDF inline.
	wsDir := t.TempDir()
	pdfPath := wsDir + "/paper.pdf"
	_ = os.WriteFile(pdfPath, []byte("%PDF-1.4\n"), 0o644)
	_ = os.WriteFile(wsDir+"/notes.md", []byte("# Hello\n$$x^2$$"), 0o644)
	reqList, _ := http.NewRequest("GET", ts.URL+"/api/files?dir="+wsDir, nil)
	reqList.Header.Set("Authorization", "Bearer "+tok)
	listRes, err := http.DefaultClient.Do(reqList)
	if err != nil || listRes.StatusCode != 200 {
		t.Fatalf("GET /api/files failed: %v %v", listRes, err)
	}
	var listOut map[string]any
	_ = json.NewDecoder(listRes.Body).Decode(&listOut)
	listRes.Body.Close()
	if files, ok := listOut["files"].([]any); !ok || len(files) != 2 {
		t.Fatalf("expected 2 workspace preview files, got %+v", listOut)
	}
	reqPDF, _ := http.NewRequest("GET", ts.URL+"/api/file?path="+pdfPath, nil)
	reqPDF.Header.Set("Authorization", "Bearer "+tok)
	pdfRes, err := http.DefaultClient.Do(reqPDF)
	if err != nil || pdfRes.StatusCode != 200 || !strings.Contains(pdfRes.Header.Get("Content-Type"), "application/pdf") {
		t.Fatalf("GET /api/file pdf failed: resp=%v err=%v", pdfRes, err)
	}
	pdfRes.Body.Close()

	// 5. Brute-force rate limiter returns 429 after 10 failed login attempts.
	for i := 0; i < 10; i++ {
		r, _ := http.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"token":"wrong"}`))
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, r.StatusCode)
		}
		r.Body.Close()
	}
	r11, _ := http.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"token":"wrong"}`))
	if r11.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("attempt 11: expected 429 Too Many Requests, got %d", r11.StatusCode)
	}
	r11.Body.Close()

	// 6. Loopback detector.
	if !IsLoopbackListen("127.0.0.1:7682") || !IsLoopbackListen("localhost:7682") || !IsLoopbackListen("[::1]:7682") {
		t.Fatal("expected loopback addresses to return true")
	}
	if IsLoopbackListen("0.0.0.0:7682") || IsLoopbackListen(":7682") || IsLoopbackListen("192.168.0.10:7682") {
		t.Fatal("expected non-loopback addresses to return false")
	}
}

func TestReaderJSWrappedDisplayMath(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}

	script := `
const assert = require('assert');
const { renderReaderHTML } = require('./web/reader.js');

const rendered = [];
const fakeKatex = {
  renderToString(expr, opts) {
    rendered.push({ expr, displayMode: !!opts.displayMode });
    return '<KATEX mode="' + (opts.displayMode ? 'display' : 'inline') + '">' + expr + '</KATEX>';
  }
};
const fakeMarked = {
  parse(md) {
    // Simulate marked with breaks: true + _emphasis_ to verify math was protected BEFORE markdown!
    return md
      .replace(/_([^_]+)_/g, '<em>$1</em>')
      .split(/\n\n+/)
      .map((p) => '<p>' + p.replace(/\n/g, '<br>') + '</p>')
      .join('\n');
  }
};

const input = [
  'Single-line: $$E = mc^2$$ and one-char $$x$$.',
  '',
  'Wrapped 3-line display equation (like tmux/TUI wrapping):',
  '$$ \\sum_{n=1}^{\\infty} \\frac{a_i - b_j}{n^2}',
  '  + \\int_0^{\\infty} e^{-x_1 - x_2} \\, dx',
  '  = \\frac{\\pi^2}{6} $$',
  '',
  'Multi-line bracket display:',
  '\\[',
  '  \\begin{aligned}',
  '    x_1 &= a + b \\\\',
  '    x_2 &= c + d',
  '  \\end{aligned}',
  '\\]',
  '',
  'Inline math $a_1 + b_2$ and wrapped inline $u_1',
  '  + v_2$ plus currency $5 and $10.',
  '',
  'Literal ellipsis prose: $$ ... $$ and code ' + String.fromCharCode(96) + '$$raw_code$$' + String.fromCharCode(96) + '.',
  '',
  String.fromCharCode(96, 96, 96) + 'latex',
  '$$in_fenced_code$$',
  String.fromCharCode(96, 96, 96),
].join('\n');

const html = renderReaderHTML(input, { katex: fakeKatex, marked: fakeMarked });

// 1. Wrapped 3-line $$...$$ rendered as display math WITHOUT <br> or <em> corruption!
const wrappedCall = rendered.find((r) => r.displayMode && r.expr.includes('\\sum_{n=1}') && r.expr.includes('\\frac{\\pi^2}{6}'));
assert(wrappedCall, 'expected wrapped 3-line $$...$$ to render via KaTeX: ' + JSON.stringify(rendered));
for (const m of html.matchAll(/<KATEX[^>]*>([\s\S]*?)<\/KATEX>/g)) {
  assert(!m[1].includes('<em>') && !m[1].includes('<br>'), 'math block corrupted by markdown: ' + m[1]);
}

// 2. Single-line and 1-char $$x$$ rendered as display math
assert(rendered.some((r) => r.displayMode && r.expr === 'E = mc^2'), 'missing single-line display');
assert(rendered.some((r) => r.displayMode && r.expr === 'x'), 'missing 1-char display');

// 3. Multi-line \[...\] preserved \\ linebreaks
const alignedCall = rendered.find((r) => r.displayMode && r.expr.includes('\\begin{aligned}') && r.expr.includes('\\\\'));
assert(alignedCall, 'expected \\[...\\] aligned block with \\\\ preserved');

// 4. Inline $a_1 + b_2$ and wrapped inline $u_1 + v_2$ rendered, currency $5/$10 skipped
assert(rendered.some((r) => !r.displayMode && r.expr === 'a_1 + b_2'), 'missing inline math');
assert(rendered.some((r) => !r.displayMode && r.expr === 'u_1 + v_2'), 'missing wrapped inline math');
assert(!rendered.some((r) => r.expr.includes('5 and')), 'currency "$5 and $10" must not render as math');

// 5. Literal $$ ... $$ and code blocks/spans NOT rendered as KaTeX
assert(!rendered.some((r) => r.expr.includes('...')), 'literal $$ ... $$ must not render as math');
assert(!rendered.some((r) => r.expr.includes('raw_code') || r.expr.includes('in_fenced_code')), 'code math must stay raw');
console.log('reader.js math tests passed:', rendered.length, 'expressions');
`
	cmd := exec.Command("node", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reader.js test failed: %v\n%s", err, string(out))
	}
}

// Pane output and workspace Markdown reach the reader as untrusted text. The rendered HTML is
// assigned to innerHTML, so raw HTML and script-capable URLs must not survive rendering.
func TestReaderJSNeutralizesUntrustedHTML(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}

	script := `
const assert = require('assert');
globalThis.window = globalThis;
const lib = require('./web/vendor/marked.min.js');
const marked = lib.marked || lib;
const { renderReaderHTML, isSafeLink } = require('./web/reader.js');

const input = [
  'Build notes',
  '<img src=x onerror="fetch(1)">',
  '',
  '<script>alert(1)</script>',
  '',
  'inline <b onmouseover=alert(1)>bold</b> and <iframe src="javascript:alert(1)"></iframe>',
  '',
  '[click](javascript:alert(1)) [tab](java\tscript:alert(1)) [data](data:text/html,<script>1</script>) [ok](https://example.org/a?b=1)',
  '',
  '[ref]: javascript:alert(1)',
  '[by reference][ref]',
  '',
  '![beacon](https://attacker.example/t.png) ![local](/api/file?path=%2Ftmp%2Fplot.png) ![api](/api/sessions?host=x)',
  '',
  '| a | b |',
  '|---|---|',
  '| <svg onload=alert(1)> | [x](vbscript:msgbox) |',
  '',
  ':ntmux:img /tmp/a b.png',
  ':ntmux:img /tmp/plot.png',
  ':ntmux:note <i>hello</i>',
  '',
  'Math stays: $a_1 + b_2$',
].join('\n');

const html = renderReaderHTML(input, { marked, katex: null });

// Parse what a browser would build: no tag other than the ones the reader itself emits may appear.
const tags = [...html.matchAll(/<\s*([a-zA-Z][a-zA-Z0-9]*)/g)].map((m) => m[1].toLowerCase());
const allowed = new Set(['p', 'br', 'a', 'img', 'table', 'thead', 'tbody', 'tr', 'th', 'td', 'div', 'code', 'pre', 'hr', 'em', 'strong']);
for (const tag of tags) assert(allowed.has(tag), 'unexpected live tag <' + tag + '> in: ' + html);

// No attacker-written event handler: the only on* attribute is the reader's own image click handler.
const handlers = [...html.matchAll(/<[^>]*\son[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)/gi)].map((m) => m[1]);
for (const h of handlers) assert.strictEqual(h, '"window.open(this.src,\'_blank\')"', 'unexpected handler ' + h);

// Links: only http(s)/mailto/anchors keep their target.
const hrefs = [...html.matchAll(/<a [^>]*href="([^"]*)"/g)].map((m) => m[1]);
assert(hrefs.includes('https://example.org/a?b=1'), 'safe link lost: ' + hrefs);
for (const h of hrefs) assert(/^(https:\/\/example\.org|#)/.test(h), 'unsafe href survived: ' + h);
assert(hrefs.filter((h) => h === '#').length >= 4, 'expected unsafe links to be blanked: ' + hrefs);

// Images: only this server's /api/file route.
const srcs = [...html.matchAll(/<img [^>]*src="([^"]*)"/g)].map((m) => m[1]);
assert(srcs.length >= 2 && srcs.every((s) => s.startsWith('/api/file?path=')), 'unexpected image sources: ' + srcs);
assert(!html.includes('src="https://attacker.example'), 'external image survived');

// The text itself is still shown, escaped.
assert(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'), 'script should be visible as text');
assert(html.includes('&lt;i&gt;hello&lt;/i&gt;'), 'note directive must stay escaped');

assert(isSafeLink('HTTPS://x') && isSafeLink('#top') && isSafeLink('mailto:a@b.c'));
assert(!isSafeLink(' javascript:alert(1)') && !isSafeLink('JaVa\nScRiPt:alert(1)') && !isSafeLink('/api/sessions') && !isSafeLink('//evil.example'));
console.log('reader.js sanitizing tests passed');
`
	cmd := exec.Command("node", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reader.js sanitizing test failed: %v\n%s", err, string(out))
	}
}

func TestPinnedDirsAPIAndMissingDetection(t *testing.T) {
	ts, _ := setupTestServer(t, "")

	dir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	// Pin an existing dir and a missing dir.
	for _, body := range []string{
		fmt.Sprintf(`{"dir":%q,"tags":["tools"]}`, dir),
		fmt.Sprintf(`{"dir":%q}`, missing),
	} {
		resp, err := http.Post(ts.URL+"/api/pinned-dirs", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 pinning dir, got %d", resp.StatusCode)
		}
	}

	// List pinned dirs and verify exists flags.
	resp, err := http.Get(ts.URL + "/api/pinned-dirs")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		PinnedDirs []struct {
			Dir    string `json:"dir"`
			Exists bool   `json:"exists"`
		} `json:"pinned_dirs"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listed)
	resp.Body.Close()
	if len(listed.PinnedDirs) != 2 {
		t.Fatalf("expected 2 pinned dirs, got %+v", listed.PinnedDirs)
	}
	existsByDir := map[string]bool{}
	for _, d := range listed.PinnedDirs {
		existsByDir[d.Dir] = d.Exists
	}
	if !existsByDir[dir] {
		t.Fatalf("expected existing dir %q to have exists=true", dir)
	}
	if existsByDir[missing] {
		t.Fatalf("expected missing dir %q to have exists=false", missing)
	}

	// Repoint missing dir to existing dir -> exists becomes true.
	repResp, err := http.Post(ts.URL+"/api/pinned-dirs/repoint", "application/json",
		strings.NewReader(fmt.Sprintf(`{"old_dir":%q,"new_dir":%q}`, missing, dir)))
	if err != nil {
		t.Fatal(err)
	}
	repResp.Body.Close()
	if repResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 repointing dir, got %d", repResp.StatusCode)
	}

	// Unpin via DELETE.
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/pinned-dirs?dir="+url.QueryEscape(dir), nil)
	delResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 deleting pinned dir, got %d", delResp.StatusCode)
	}
}

func TestBatchScreensAttachCheckAndInstantSSEPush(t *testing.T) {
	ts, _ := setupTestServer(t, "")

	post := func(path, body string) *http.Response {
		t.Helper()
		res, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	for _, name := range []string{"scr-one", "scr-two"} {
		if res := post("/api/sessions", fmt.Sprintf(`{"name":%q,"cmd":["/bin/sh"],"cwd":%q}`, name, t.TempDir())); res.StatusCode != http.StatusCreated {
			t.Fatalf("create %s: %d", name, res.StatusCode)
		}
	}
	post("/api/sessions/scr-one/send", `{"text":"echo BATCH_SCREEN_MARKER","enter":true}`)

	// Batched screens: order preserved, per-id errors, marker visible.
	type screens struct {
		Screens []screenResult `json:"screens"`
	}
	var got screens
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := http.Get(ts.URL + "/api/screens?id=scr-one&id=scr-two&id=no-such-session&lines=25&clean=1")
		if err != nil {
			t.Fatal(err)
		}
		got = screens{}
		_ = json.NewDecoder(res.Body).Decode(&got)
		res.Body.Close()
		if len(got.Screens) == 3 && strings.Contains(got.Screens[0].Text, "BATCH_SCREEN_MARKER") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("marker never appeared in batched screens: %+v", got)
		}
		time.Sleep(150 * time.Millisecond)
	}
	if got.Screens[0].ID != "scr-one" || got.Screens[1].ID != "scr-two" || got.Screens[2].ID != "no-such-session" {
		t.Fatalf("batched screens out of order: %+v", got.Screens)
	}
	if got.Screens[0].Error != "" || got.Screens[1].Error != "" {
		t.Fatalf("unexpected errors: %+v", got.Screens)
	}
	if got.Screens[2].Error == "" {
		t.Fatal("expected an error for a missing session")
	}

	res, err := http.Get(ts.URL + "/api/screens")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 without ids, got %d", res.StatusCode)
	}

	// Single-screen endpoint still reports status and text.
	res, err = http.Get(ts.URL + "/api/sessions/scr-one/screen?lines=25")
	if err != nil {
		t.Fatal(err)
	}
	var one map[string]any
	_ = json.NewDecoder(res.Body).Decode(&one)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(fmt.Sprint(one["text"]), "BATCH_SCREEN_MARKER") || one["status"] == "" {
		t.Fatalf("single screen: %d %v", res.StatusCode, one)
	}

	// Attach pre-check uses an exact name: "scr" must not prefix-match "scr-one".
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/sessions/scr"
	if _, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {ts.URL}}); err == nil {
		t.Fatal("expected attach to a prefix-only name to fail")
	} else if resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for prefix-only name, got %v", resp)
	}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/sessions/scr-one", http.Header{"Origin": {ts.URL}})
	if err != nil {
		t.Fatalf("attach to existing session failed: %v", err)
	}
	conn.Close()

	// SSE: a mutation is pushed right away, well before the 3s poll tick.
	sse, err := http.Get(ts.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer sse.Body.Close()
	events := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(sse.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if line := sc.Text(); strings.HasPrefix(line, "data: ") {
				events <- line
			}
		}
		close(events)
	}()
	select {
	case <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("no initial SSE snapshot")
	}
	start := time.Now()
	post("/api/sessions/scr-two/pin", `{"pinned":true}`)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("SSE stream closed")
			}
			if strings.Contains(ev, `"pinned":true`) {
				if d := time.Since(start); d > 2*time.Second {
					t.Fatalf("pin pushed after %v; expected an immediate push", d)
				}
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("pin change was not pushed over SSE within 2s")
		}
	}
}
