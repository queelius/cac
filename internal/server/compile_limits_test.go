package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/queelius/ntmux/internal/config"
)

func compilePost(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"path": path})
	rec := guardDo(s, "POST", "/api/compile", "127.0.0.1:7682", map[string]string{"Content-Type": "application/json"}, string(b))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestCompileFileNameCannotBecomeAnOption(t *testing.T) {
	s := newAssetTestServer(t)
	// Prints its arguments one per line, like a compiler that takes options before the file.
	s.Cfg.Compilers["demo"] = config.CompilerConfig{Cmd: []string{"/usr/bin/printf", `%s\n`, "{file}"}}
	dir := t.TempDir()
	evil := filepath.Join(dir, "-pdflatex=sh.demo")
	if err := os.WriteFile(evil, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := compilePost(t, s, evil)
	if code != http.StatusOK {
		t.Fatalf("compile: %d %v", code, out)
	}
	log, _ := out["log"].(string)
	if strings.TrimSpace(log) != "./-pdflatex=sh.demo" {
		t.Fatalf("file argument was passed as %q, want it prefixed with ./", log)
	}
}

func TestCompileOutputIsCappedAndTimeoutKillsTheWholeGroup(t *testing.T) {
	s := newAssetTestServer(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "child-survived")
	// A compiler that floods its output, and starts a helper that would outlive it.
	s.Cfg.Compilers["flood"] = config.CompilerConfig{
		Cmd:        []string{"/bin/sh", "-c", `(sleep 3; touch "$0") & yes 0123456789abcdef`, marker},
		TimeoutSec: 1,
	}
	src := filepath.Join(dir, "a.flood")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := compilePost(t, s, src)
	if code != http.StatusUnprocessableEntity || !strings.Contains(out["error"].(string), "timed out") {
		t.Fatalf("flooding compiler: %d %v", code, out["error"])
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a helper started by the compiler survived the timeout")
	}

	compileLocksMu.Lock()
	n := len(compileLocks)
	compileLocksMu.Unlock()
	if n != 0 {
		t.Fatalf("%d compile lock(s) left behind", n)
	}

	c := &cappedBuffer{max: 10}
	c.Write([]byte("0123456"))
	c.Write([]byte("789abcdef"))
	if c.String() != "0123456789" {
		t.Fatalf("cappedBuffer kept %q", c.String())
	}
}

func TestCompileConcurrencyIsCapped(t *testing.T) {
	s := newAssetTestServer(t)
	s.Cfg.Compilers["demo"] = config.CompilerConfig{Cmd: []string{"/bin/true"}}
	src := filepath.Join(t.TempDir(), "a.demo")
	_ = os.WriteFile(src, []byte("x"), 0o600)
	for i := 0; i < maxConcurrentCompiles; i++ {
		if !compileSlots.acquire() {
			t.Fatal("could not fill compile slots")
		}
	}
	code, _ := compilePost(t, s, src)
	for i := 0; i < maxConcurrentCompiles; i++ {
		compileSlots.release()
	}
	if code != http.StatusTooManyRequests {
		t.Fatalf("compile beyond the cap: got %d, want 429", code)
	}
}
