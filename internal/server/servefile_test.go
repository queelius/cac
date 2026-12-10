package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeFileChecksTheRealFileNotTheLinkName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := newGuardServer(t, "")

	secret := filepath.Join(home, "id_ed25519")
	if err := os.WriteFile(secret, []byte("PRIVATE KEY MATERIAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(home, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "innocent.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	goodLink := filepath.Join(home, "alias.txt")
	if err := os.Symlink(notes, goodLink); err != nil {
		t.Fatal(err)
	}

	get := func(path string) *httptest.ResponseRecorder {
		return guardDo(s, "GET", "/api/file?path="+path, "127.0.0.1:7682", nil, "")
	}
	if rec := get(notes); rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("plain file: got %d %q", rec.Code, rec.Body.String())
	}
	if rec := get(goodLink); rec.Code != http.StatusOK {
		t.Fatalf("link to an allowed file should still work: got %d", rec.Code)
	}
	rec := get(link)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Fatalf("link to a file with a disallowed extension: got %d %q", rec.Code, rec.Body.String())
	}
	if rec := get(home + "/"); rec.Code == http.StatusOK {
		t.Fatalf("directory must not be served")
	}
}
