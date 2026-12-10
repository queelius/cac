package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/queelius/ntmux/internal/config"
)

func TestCompileEndpointSecurityCustomAndTex(t *testing.T) {
	srv := newAssetTestServer(t)
	// Add a custom compiler for ".demo" with no output file (returns stdout in log).
	srv.Cfg.Compilers["demo"] = config.CompilerConfig{
		Cmd: []string{"/bin/sh", "-c", `printf "COMPILED:%s:%s" "$1" "$2"`, "--", "{file}", "{stem}"},
	}
	// Add a custom compiler for ".in" -> ".txt" output file.
	srv.Cfg.Compilers["in"] = config.CompilerConfig{
		Cmd:       []string{"/bin/cp", "{file}", "{output}"},
		OutputExt: ".txt",
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	post := func(body string) (*http.Response, map[string]any) {
		t.Helper()
		res, err := http.Post(ts.URL+"/api/compile", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		return res, out
	}

	// Reject relative path, unconfigured extension, missing file, and outside allowed roots.
	if res, _ := post(`{"path":"relative.tex"}`); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("relative path: want 400, got %d", res.StatusCode)
	}
	if res, _ := post(`{"path":"/etc/passwd"}`); res.StatusCode != http.StatusForbidden {
		t.Fatalf("unconfigured ext: want 403, got %d", res.StatusCode)
	}
	if res, _ := post(`{"path":"/etc/fake.tex"}`); res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusForbidden {
		t.Fatalf("outside roots: want 403/404, got %d", res.StatusCode)
	}
	missing := filepath.Join(t.TempDir(), "missing.tex")
	b, _ := json.Marshal(map[string]string{"path": missing})
	if res, _ := post(string(b)); res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing .tex: want 404, got %d", res.StatusCode)
	}

	dir := t.TempDir()

	// 1. Custom compiler without output_ext returns stdout log and appears in /api/files.
	demoPath := filepath.Join(dir, "hello.demo")
	if err := os.WriteFile(demoPath, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]string{"path": demoPath})
	res, out := post(string(b))
	if res.StatusCode != http.StatusOK || out["ok"] != true {
		t.Fatalf("custom demo compile failed: %d %v", res.StatusCode, out)
	}
	if got, _ := out["log"].(string); got != "COMPILED:hello.demo:hello" {
		t.Fatalf("unexpected placeholder expansion log: %q", got)
	}

	// /api/files automatically lists configured compiler extensions and returns the compilers map.
	fRes, err := http.Get(ts.URL + "/api/files?dir=" + dir)
	if err != nil {
		t.Fatal(err)
	}
	var fBody struct {
		Files     []workspaceFile         `json:"files"`
		Compilers map[string]compilerMeta `json:"compilers"`
	}
	_ = json.NewDecoder(fRes.Body).Decode(&fBody)
	fRes.Body.Close()
	if len(fBody.Files) != 1 || fBody.Files[0].Rel != "hello.demo" {
		t.Fatalf("expected hello.demo in /api/files, got %+v", fBody.Files)
	}
	if fBody.Compilers[".tex"].OutputExt != ".pdf" || fBody.Compilers[".in"].OutputExt != ".txt" {
		t.Fatalf("unexpected compilers map: %+v", fBody.Compilers)
	}

	// 2. Custom compiler with output_ext produces sibling file.
	inPath := filepath.Join(dir, "sample.in")
	if err := os.WriteFile(inPath, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]string{"path": inPath})
	res, out = post(string(b))
	if res.StatusCode != http.StatusOK || out["ok"] != true {
		t.Fatalf("sample.in compile failed: %d %v", res.StatusCode, out)
	}
	outPath, _ := out["output_path"].(string)
	if raw, err := os.ReadFile(outPath); err != nil || string(raw) != "payload" {
		t.Fatalf("expected copied output at %q, got %q err=%v", outPath, string(raw), err)
	}

	// 3. Built-in .tex compiler (when a TeX engine is installed).
	texCfg, _ := srv.Cfg.CompilerFor(".tex")
	if _, _, _, err := resolveCompilerCommand(texCfg, filepath.Join(dir, "doc.tex")); err != nil {
		return
	}

	goodTex := filepath.Join(dir, "good.tex")
	if err := os.WriteFile(goodTex, []byte(`\documentclass{article}\begin{document}Hello $x^2$.\end{document}`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]string{"path": goodTex})
	res, out = post(string(b))
	if res.StatusCode != http.StatusOK || out["ok"] != true {
		t.Fatalf("good.tex compile failed: status=%d out=%v", res.StatusCode, out)
	}
	if pdfPath, _ := out["output_path"].(string); !strings.HasSuffix(pdfPath, ".pdf") {
		t.Fatalf("expected .pdf output_path, got %q", pdfPath)
	}

	badTex := filepath.Join(dir, "bad.tex")
	if err := os.WriteFile(badTex, []byte(`\documentclass{article}\begin{document}\undefinedmacro\end{document}`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]string{"path": badTex})
	res, out = post(string(b))
	if res.StatusCode != http.StatusUnprocessableEntity || out["ok"] != false {
		t.Fatalf("bad.tex expected 422 ok=false, got status=%d out=%v", res.StatusCode, out)
	}
	if logStr, _ := out["log"].(string); !strings.Contains(logStr, "undefinedmacro") && !bytes.Contains([]byte(logStr), []byte("!")) {
		t.Fatalf("expected error details in log, got: %q", logStr)
	}
}
