package meta

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestStorePersistsProjectAndMultiTags(t *testing.T) {
	p := filepath.Join(t.TempDir(), "meta.json")
	s := Open(p)

	if err := s.SetProject("pequalnp", "/home/u/github/pequalnp", "pequalnp"); err != nil {
		t.Fatal(err)
	}
	tags, err := s.AddTags("pequalnp", "/home/u/github/pequalnp", []string{"Math", "lean", "math"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tags, []string{"lean", "math"}) {
		t.Fatalf("unexpected tags: %v", tags)
	}

	// Re-open store and simulate a brand new session in the same directory: inherits persistent project & tags!
	s2 := Open(p)
	proj, gotTags := s2.Lookup("pequalnp-2", "/home/u/github/pequalnp", "", nil)
	if proj != "pequalnp" || !reflect.DeepEqual(gotTags, []string{"lean", "math"}) {
		t.Fatalf("expected inherited project/tags, got proj=%q tags=%v", proj, gotTags)
	}

	after, err := s2.RemoveTags("pequalnp", "/home/u/github/pequalnp", []string{"lean"})
	if err != nil || !reflect.DeepEqual(after, []string{"math"}) {
		t.Fatalf("expected [math] after remove, got %v err=%v", after, err)
	}
}

func TestStorePinnedDirsCRUDAndRepoint(t *testing.T) {
	p := filepath.Join(t.TempDir(), "meta.json")
	s := Open(p)

	d1, err := s.PinDir(PinnedDir{Dir: "/tmp/proj-a", Tags: []string{"Tools", "go"}, Note: "main repo"})
	if err != nil {
		t.Fatal(err)
	}
	if d1.Label != "proj-a" || d1.Host != "local" || !reflect.DeepEqual(d1.Tags, []string{"go", "tools"}) {
		t.Fatalf("unexpected pinned dir: %+v", d1)
	}

	// Upsert updates existing entry rather than duplicating.
	if _, err := s.PinDir(PinnedDir{Dir: "/tmp/proj-a/", Tags: []string{"web"}}); err != nil {
		t.Fatal(err)
	}
	s2 := Open(p)
	got := s2.ListPinnedDirs()
	if len(got) != 1 || !reflect.DeepEqual(got[0].Tags, []string{"web"}) {
		t.Fatalf("expected 1 updated pinned dir, got %+v", got)
	}

	// Repoint updates path & auto-updates default label.
	rep, err := s2.RepointDir("local", "/tmp/proj-a", "/tmp/proj-renamed")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Dir != "/tmp/proj-renamed" || rep.Label != "proj-renamed" {
		t.Fatalf("unexpected repointed dir: %+v", rep)
	}

	if err := s2.UnpinDir("local", "/tmp/proj-renamed"); err != nil {
		t.Fatal(err)
	}
	if rem := Open(p).ListPinnedDirs(); len(rem) != 0 {
		t.Fatalf("expected 0 pinned dirs after unpin, got %+v", rem)
	}
}

func TestRepointDirDeduplicatesAndMergesTags(t *testing.T) {
	st := Open(t.TempDir() + "/meta.json")
	if _, err := st.PinDir(PinnedDir{Host: "local", Dir: "/tmp/old", Tags: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PinDir(PinnedDir{Host: "local", Dir: "/tmp/new", Tags: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	merged, err := st.RepointDir("local", "/tmp/old", "/tmp/new")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ListPinnedDirs()) != 1 {
		t.Fatalf("expected deduplicated 1 pinned dir, got %d", len(st.ListPinnedDirs()))
	}
	if len(merged.Tags) != 2 {
		t.Fatalf("expected merged tags [a b], got %v", merged.Tags)
	}
}

func TestStoreFilesArePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "meta.json")
	s := Open(path)
	if err := s.SetProject("sess", "/tmp/project-x", "secret-project"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("meta.json mode = %04o, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("state dir mode = %04o, want 0700", di.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}
