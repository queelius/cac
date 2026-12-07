package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/queelius/cac/internal/config"
	"github.com/queelius/cac/internal/omni"
	"github.com/queelius/cac/internal/themes"
	"github.com/queelius/cac/internal/tmux"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/reader.js
var readerJS []byte

const Version = "0.1.0"

// Server serves the HTTP/JSON API, SSE event stream, WebSocket PTY bridge, and embedded Web UI.
type Server struct {
	Cfg    *config.Config
	Client *tmux.Client
	mux    *http.ServeMux
}

func New(cfg *config.Config, client *tmux.Client) *Server {
	s := &Server{
		Cfg:    cfg,
		Client: client,
		mux:    http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	// Public shell & discovery
	s.mux.HandleFunc("GET /", s.handleIndex)
	s.mux.HandleFunc("GET /reader.js", s.handleReaderJS)
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /llms.txt", s.handleLLMsTxt)

	// Structured REST API
	s.mux.HandleFunc("GET /api/presets", s.withAuth(s.handlePresets))
	s.mux.HandleFunc("GET /api/themes", s.withAuth(s.handleThemes))
	s.mux.HandleFunc("GET /api/sessions", s.withAuth(s.handleListSessions))
	s.mux.HandleFunc("POST /api/sessions", s.withAuth(s.handleCreateSession))
	s.mux.HandleFunc("GET /api/sessions/{id}", s.withAuth(s.handleGetSession))
	s.mux.HandleFunc("GET /api/sessions/{id}/screen", s.withAuth(s.handleScreen))
	s.mux.HandleFunc("POST /api/sessions/{id}/send", s.withAuth(s.handleSend))
	s.mux.HandleFunc("POST /api/sessions/{id}/wait", s.withAuth(s.handleWait))
	s.mux.HandleFunc("POST /api/sessions/{id}/restart", s.withAuth(s.handleRestart))
	s.mux.HandleFunc("POST /api/sessions/{id}/rename", s.withAuth(s.handleRename))
	s.mux.HandleFunc("POST /api/sessions/{id}/pin", s.withAuth(s.handlePin))
	s.mux.HandleFunc("POST /api/sessions/{id}/note", s.withAuth(s.handleNote))
	s.mux.HandleFunc("POST /api/sessions/{id}/tags", s.withAuth(s.handleTags))
	s.mux.HandleFunc("POST /api/sessions/{id}/project", s.withAuth(s.handleProject))
	s.mux.HandleFunc("POST /api/sessions/{id}/status", s.withAuth(s.handleSetStatus))
	s.mux.HandleFunc("DELETE /api/sessions/{id}", s.withAuth(s.handleDeleteSession))
	s.mux.HandleFunc("POST /api/omni", s.withAuth(s.handleLaunchOmni))
	s.mux.HandleFunc("POST /api/upload", s.withAuth(s.handleUpload))
	s.mux.HandleFunc("GET /api/file", s.withAuth(s.handleServeImageFile))

	// Streaming & interactive PTY
	s.mux.HandleFunc("GET /api/events", s.withAuth(s.handleEvents))
	s.mux.HandleFunc("GET /ws/sessions/{id}", s.withAuth(s.handleWSAttach))
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Cfg.Token != "" {
			tok := ""
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				tok = strings.TrimPrefix(auth, "Bearer ")
			} else if q := r.URL.Query().Get("token"); q != "" {
				tok = q
			}
			if subtle.ConstantTimeCompare([]byte(tok), []byte(s.Cfg.Token)) != 1 {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized: missing or invalid bearer token")
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handleReaderJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(readerJS)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"version":       Version,
		"socket":        s.Cfg.Socket,
		"hosts":         append([]string{"local"}, s.Cfg.HostNames()...),
		"auth_required": s.Cfg.Token != "",
	})
}

func (s *Server) handlePresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"presets": s.Cfg.Presets,
		"hosts":   append([]string{"local"}, s.Cfg.HostNames()...),
	})
}

func (s *Server) handleThemes(w http.ResponseWriter, r *http.Request) {
	dir, _ := themes.EnsureDir("")
	writeJSON(w, http.StatusOK, map[string]any{
		"dir":    dir,
		"themes": themes.LoadAll(dir),
	})
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	hostFilter := r.URL.Query().Get("host")
	includeScreen := r.URL.Query().Get("screen") != "0"

	if hostFilter != "" {
		list, err := s.Client.ListSessions(r.Context(), hostFilter, includeScreen)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"sessions":    nonNilSessions(list),
			"host_errors": []tmux.HostError{},
		})
		return
	}

	sessions, hostErrs := s.Client.ListAllHosts(r.Context(), includeScreen)
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions":    nonNilSessions(sessions),
		"host_errors": nonNilHostErrors(hostErrs),
	})
}

type createSessionReq struct {
	Name   string            `json:"name"`
	Preset string            `json:"preset"`
	Cmd    []string          `json:"cmd"`
	Cwd    string            `json:"cwd"`
	Host   string            `json:"host"`
	Note   string            `json:"note"`
	Env    map[string]string `json:"env"`
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req createSessionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	opts := tmux.NewOptions{
		Name:  req.Name,
		Host:  req.Host,
		Agent: req.Preset,
		Cwd:   req.Cwd,
		Cmd:   req.Cmd,
		Note:  req.Note,
		Env:   req.Env,
	}
	if req.Preset != "" {
		if p, ok := s.Cfg.Presets[req.Preset]; ok {
			if len(opts.Cmd) == 0 {
				opts.Cmd = p.Cmd
			}
			if len(p.Env) > 0 {
				merged := make(map[string]string, len(p.Env)+len(opts.Env))
				for k, v := range p.Env {
					merged[k] = v
				}
				for k, v := range opts.Env {
					merged[k] = v
				}
				opts.Env = merged
			}
		} else if len(opts.Cmd) == 0 {
			// Treat unknown preset name as a direct command if cmd wasn't explicitly passed.
			opts.Cmd = []string{req.Preset}
		}
	}

	sess, err := s.Client.NewSession(r.Context(), opts)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"session": sess})
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	sess, err := s.Client.GetSession(r.Context(), ref)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess})
}

func (s *Server) handleScreen(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	lines := 100
	if raw := r.URL.Query().Get("lines"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 5000 {
			lines = n
		}
	}
	ansi := r.URL.Query().Get("ansi") == "1" || r.URL.Query().Get("ansi") == "true"
	cleanMode := r.URL.Query().Get("clean") == "1" || r.URL.Query().Get("clean") == "true"

	text, err := s.Client.CapturePane(r.Context(), ref, lines, ansi && !cleanMode)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if cleanMode {
		text = tmux.CleanTranscript(text)
	}
	sess, _ := s.Client.GetSession(r.Context(), ref)
	status := tmux.StatusIdle
	if sess != nil {
		status = sess.Status
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":     ref.String(),
		"status": status,
		"lines":  lines,
		"ansi":   ansi,
		"text":   text,
	})
}

type sendReq struct {
	Text  string   `json:"text"`
	Enter *bool    `json:"enter"`
	Keys  []string `json:"keys"`
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req sendReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if req.Text == "" && len(req.Keys) == 0 && (req.Enter == nil || !*req.Enter) {
		writeJSONError(w, http.StatusBadRequest, "provide at least one of 'text', 'keys', or 'enter: true'")
		return
	}

	if req.Text != "" || (req.Enter != nil && *req.Enter) {
		pressEnter := true
		if req.Enter != nil {
			pressEnter = *req.Enter
		}
		if err := s.Client.SendText(r.Context(), ref, req.Text, pressEnter); err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	if len(req.Keys) > 0 {
		if err := s.Client.SendKeys(r.Context(), ref, req.Keys...); err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String()})
}

type waitReq struct {
	For        []string `json:"for"`
	TimeoutSec int      `json:"timeout_sec"`
	Screen     *bool    `json:"screen"`
}

func (s *Server) handleWait(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req waitReq
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	if timeoutSec > 600 {
		timeoutSec = 600
	}

	var targets []tmux.Status
	for _, raw := range req.For {
		if st, ok := tmux.ParseStatus(raw); ok {
			targets = append(targets, st)
		}
	}

	waitCtx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutSec)*time.Second)
	defer cancel()

	sess, matched, err := s.Client.WaitForStatus(waitCtx, ref, targets, 750*time.Millisecond)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}

	resp := map[string]any{
		"matched": matched,
		"session": sess,
	}
	if sess != nil {
		resp["status"] = sess.Status
	}
	includeScreen := req.Screen == nil || *req.Screen
	if includeScreen {
		if txt, err := s.Client.CapturePane(r.Context(), ref, 80, false); err == nil {
			resp["screen"] = txt
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	if err := s.Client.RestartSession(r.Context(), ref); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String()})
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: 'name' is required")
		return
	}
	sess, err := s.Client.RenameSession(r.Context(), ref, req.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess})
}

func (s *Server) handlePin(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req struct {
		Pinned bool `json:"pinned"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: expected {\"pinned\": true|false}")
		return
	}
	if err := s.Client.SetPinned(r.Context(), ref, req.Pinned); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String(), "pinned": req.Pinned})
}

func (s *Server) handleNote(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req struct {
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: expected {\"note\": \"...\"}")
		return
	}
	if err := s.Client.SetNote(r.Context(), ref, req.Note); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String(), "note": strings.TrimSpace(req.Note)})
}

func (s *Server) handleTags(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req struct {
		Tags   []string `json:"tags"`
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	var (
		out []string
		err error
	)
	switch {
	case len(req.Add) > 0:
		out, err = s.Client.AddTags(r.Context(), ref, req.Add)
	case len(req.Remove) > 0:
		out, err = s.Client.RemoveTags(r.Context(), ref, req.Remove)
	default:
		out, err = s.Client.SetTags(r.Context(), ref, req.Tags)
	}
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	if out == nil {
		out = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String(), "tags": out})
}

func (s *Server) handleProject(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req struct {
		Project string `json:"project"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: expected {\"project\": \"...\"}")
		return
	}
	if err := s.Client.SetProject(r.Context(), ref, req.Project); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String(), "project": strings.TrimSpace(req.Project)})
}

func (s *Server) handleSetStatus(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	var req struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	st, ok := tmux.ParseStatus(req.Status)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid status: expected working, waiting, or idle")
		return
	}
	if err := s.Client.SetStatus(r.Context(), ref, st); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String(), "status": st})
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	ref := tmux.ParseRef(r.PathValue("id"))
	if err := s.Client.KillSession(r.Context(), ref); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": ref.String()})
}

func (s *Server) handleLaunchOmni(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"` // agy, claude, codex, or shell
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.Agent == "" {
		req.Agent = "agy"
	}
	base := "http://" + r.Host
	if r.TLS != nil {
		base = "https://" + r.Host
	}
	dir, err := omni.EnsureWorkspace("", base)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Reuse existing "omni" session if already running.
	if existing, err := s.Client.GetSession(r.Context(), tmux.ParseRef("omni")); err == nil {
		writeJSON(w, http.StatusOK, map[string]any{"session": existing, "workspace": dir, "reused": true})
		return
	}
	var cmd []string
	if p, ok := s.Cfg.Presets[req.Agent]; ok {
		cmd = p.Cmd
	} else if req.Agent != "shell" {
		cmd = []string{req.Agent}
	}
	sess, err := s.Client.NewSession(r.Context(), tmux.NewOptions{
		Name:  "omni",
		Host:  "local",
		Agent: req.Agent,
		Cwd:   dir,
		Cmd:   cmd,
		Note:  "Fleet commander (INSTRUCTIONS.md)",
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.Client.SetPinned(r.Context(), tmux.ParseRef(sess.ID), true)
	_, _ = s.Client.AddTags(r.Context(), tmux.ParseRef(sess.ID), []string{"omni"})
	sess, _ = s.Client.GetSession(r.Context(), tmux.ParseRef(sess.ID))
	writeJSON(w, http.StatusCreated, map[string]any{"session": sess, "workspace": dir, "reused": false})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	// Accept raw image body or multipart upload (up to 20MB), save into /tmp/cac-uploads/
	r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
	var (
		data []byte
		ext  = ".png"
		err  error
	)
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err = r.ParseMultipartForm(20 << 20); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid multipart upload: "+err.Error())
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "missing 'file' form field")
			return
		}
		defer f.Close()
		if e := strings.ToLower(filepath.Ext(hdr.Filename)); isAllowedImageExt(e) {
			ext = e
		}
		data, err = io.ReadAll(f)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "read upload: "+err.Error())
			return
		}
	} else {
		switch {
		case strings.Contains(ct, "jpeg"), strings.Contains(ct, "jpg"):
			ext = ".jpg"
		case strings.Contains(ct, "webp"):
			ext = ".webp"
		case strings.Contains(ct, "gif"):
			ext = ".gif"
		case strings.Contains(ct, "svg"):
			ext = ".svg"
		}
		data, err = io.ReadAll(r.Body)
		if err != nil || len(data) == 0 {
			writeJSONError(w, http.StatusBadRequest, "empty upload body")
			return
		}
	}

	dir := filepath.Join(os.TempDir(), fmt.Sprintf("cac-uploads-%d", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rb := make([]byte, 4)
	_, _ = rand.Read(rb)
	filename := fmt.Sprintf("img-%s-%s%s", time.Now().Format("20060102-150405"), hex.EncodeToString(rb), ext)
	fullPath := filepath.Join(dir, filename)
	if err := os.WriteFile(fullPath, data, 0o600); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"path": fullPath,
		"url":  "/api/file?path=" + fullPath,
		"size": len(data),
	})
}

func (s *Server) handleServeImageFile(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" || !filepath.IsAbs(p) {
		writeJSONError(w, http.StatusBadRequest, "absolute image path required")
		return
	}
	clean := filepath.Clean(p)
	if !isAllowedImageExt(strings.ToLower(filepath.Ext(clean))) {
		writeJSONError(w, http.StatusForbidden, "only image files (.png, .jpg, .jpeg, .gif, .webp, .svg) are served")
		return
	}
	fi, err := os.Stat(clean)
	if err != nil || fi.IsDir() {
		writeJSONError(w, http.StatusNotFound, "image not found")
		return
	}
	http.ServeFile(w, r, clean)
}

func isAllowedImageExt(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return true
	default:
		return false
	}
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

	sendSnapshot := func(lastPayload string) string {
		sessions, hostErrs := s.Client.ListAllHosts(r.Context(), true)
		payload, err := json.Marshal(map[string]any{
			"sessions":    nonNilSessions(sessions),
			"host_errors": nonNilHostErrors(hostErrs),
		})
		if err != nil {
			return lastPayload
		}
		str := string(payload)
		if str != lastPayload {
			_, _ = fmt.Fprintf(w, "event: sessions\ndata: %s\n\n", str)
			flusher.Flush()
		}
		return str
	}

	last := sendSnapshot("")
	pollTick := time.NewTicker(1500 * time.Millisecond)
	keepaliveTick := time.NewTicker(15 * time.Second)
	defer pollTick.Stop()
	defer keepaliveTick.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-pollTick.C:
			last = sendSnapshot(last)
		case <-keepaliveTick.C:
			_, _ = fmt.Fprintf(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleLLMsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	base := "http://" + r.Host
	if r.TLS != nil {
		base = "https://" + r.Host
	}
	fmt.Fprintf(w, `# cac (Coding Agent Console) — HTTP API for Agentic LLMs & Automation
# Version: %s | tmux socket: %s

cac manages interactive CLI coding agents (claude, codex, agy, shells, remote SSH)
as isolated tmux sessions (one session per task on socket -L %s).

## Session ID Convention
- Local session:  <name>           (e.g. "myrepo-claude")
- Remote session: <name>@<host>    (e.g. "myrepo-codex@gpu01")

## Status Values
- "working" : active output / spinner / running tool
- "waiting" : waiting for user confirmation / approval / input
- "idle"    : ready for next prompt
- "exited"  : process exited (output preserved via remain-on-exit)

## Endpoints (JSON)
GET    %s/api/health
       -> {ok, version, socket, hosts, auth_required}

GET    %s/api/presets
       -> {presets, hosts}

GET    %s/api/sessions[?host=local&screen=1]
       -> {sessions: [{id, name, host, agent, status, cwd, git_branch, tail, ...}], host_errors: [...]}

POST   %s/api/sessions
       Body: {"preset": "claude|codex|agy|shell", "name": "optional", "cwd": "/path", "cmd": ["optional"], "host": "local", "note": ""}
       -> 201 {session}

GET    %s/api/sessions/{id}
       -> {session}

GET    %s/api/sessions/{id}/screen[?lines=100&ansi=0]
       -> {id, status, lines, ansi, text}

POST   %s/api/sessions/{id}/send
       Body: {"text": "run pytest", "enter": true}  OR  {"keys": ["C-c"]}
       Notes: "text" is safely pasted via tmux load-buffer/paste-buffer (multi-line safe).
              "enter" defaults to true when "text" is non-empty.

POST   %s/api/sessions/{id}/wait
       Body: {"for": ["idle", "waiting", "exited"], "timeout_sec": 60, "screen": true}
       -> {matched, status, session, screen}

POST   %s/api/sessions/{id}/restart
       -> respawns the pane with its original command

POST   %s/api/sessions/{id}/rename
       Body: {"name": "new-session-name"}
       -> {session}

POST   %s/api/sessions/{id}/pin
       Body: {"pinned": true}
       -> {ok, id, pinned}

POST   %s/api/sessions/{id}/note
       Body: {"note": "waiting on clab job"}
       -> {ok, id, note}

POST   %s/api/sessions/{id}/tags
       Body: {"tags": ["math","lean"]}  OR  {"add": ["paper"]}  OR  {"remove": ["wip"]}
       -> {ok, id, tags}

POST   %s/api/sessions/{id}/project
       Body: {"project": "my-project"}
       -> {ok, id, project}

GET    %s/api/themes
       -> {dir, themes: [{id, name, ui, xterm}]}

POST   %s/api/sessions/{id}/status
       Body: {"status": "working|waiting|idle"}

DELETE %s/api/sessions/{id}
       -> kills the tmux session

GET    %s/api/events
       -> Server-Sent Events (event: sessions) on every status/session change

WS     %s/ws/sessions/{id}[?cols=120&rows=36]
       -> Raw PTY WebSocket attached to tmux. Send {"type":"resize","cols":120,"rows":36} to resize.

## Quick curl Workflow Example
# 1. Spawn a session
curl -s -X POST %s/api/sessions -d '{"preset":"codex","cwd":"/tmp","name":"demo"}'
# 2. Send a prompt
curl -s -X POST %s/api/sessions/demo/send -d '{"text":"summarize README.md","enter":true}'
# 3. Wait for completion and inspect screen
curl -s -X POST %s/api/sessions/demo/wait -d '{"for":["idle","waiting"],"timeout_sec":120}'
# 4. Interrupt or kill
curl -s -X POST %s/api/sessions/demo/send -d '{"keys":["C-c"]}'
curl -s -X DELETE %s/api/sessions/demo
`,
		Version, s.Cfg.Socket, s.Cfg.Socket,
		base, base, base, base, base, base, base, base, base, base, base, base, base, base, base, base, base, base,
		strings.Replace(base, "http", "ws", 1),
		base, base, base, base, base,
	)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func nonNilSessions(s []tmux.Session) []tmux.Session {
	if s == nil {
		return []tmux.Session{}
	}
	return s
}

func nonNilHostErrors(e []tmux.HostError) []tmux.HostError {
	if e == nil {
		return []tmux.HostError{}
	}
	return e
}
