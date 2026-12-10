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
	"time"
)

func uploadRaw(s *Server, contentType string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/upload", bytes.NewReader(body))
	req.Host = "127.0.0.1:7682"
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestUploadAcceptsOnlyRealRasterImages(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s := newGuardServer(t, "")
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

	rec := uploadRaw(s, "image/png", png)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PNG upload: got %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	path, _ := out["path"].(string)
	if !strings.HasSuffix(path, ".png") {
		t.Fatalf("expected a .png path, got %q", path)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("upload should be a 0600 file: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("upload folder should be 0700: %v %v", fi, err)
	}

	// The extension comes from the bytes, not from what the client claims.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	for name, tc := range map[string]struct {
		ct   string
		body []byte
	}{
		"svg":                    {"image/svg+xml", svg},
		"svg labelled as png":    {"image/png", svg},
		"html labelled as png":   {"image/png", []byte("<html><script>alert(1)</script></html>")},
		"script labelled as gif": {"image/gif", []byte("#!/bin/sh\nid\n")},
	} {
		if rec := uploadRaw(s, tc.ct, tc.body); rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s: got %d, want 415", name, rec.Code)
		}
	}
}

func TestUploadRefusesUnsafeFolderAndPrunesOldFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	s := newGuardServer(t, "")
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	dir := uploadDir()

	// Someone else got there first and left a symlink: refuse instead of writing through it.
	elsewhere := filepath.Join(tmp, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, dir); err != nil {
		t.Fatal(err)
	}
	if rec := uploadRaw(s, "image/png", png); rec.Code != http.StatusInternalServerError {
		t.Fatalf("symlinked upload folder: got %d, want 500", rec.Code)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("upload was written through the symlink: %v", entries)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	// A normal folder: old uploads are removed by the next upload, fresh ones stay.
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "img-20200101-000000-deadbeef.png")
	if err := os.WriteFile(old, png, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * uploadMaxAge)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if rec := uploadRaw(s, "image/png", png); rec.Code != http.StatusCreated {
		t.Fatalf("upload: got %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old upload was not pruned: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("expected exactly the new upload, got %d entries", len(entries))
	}
}
