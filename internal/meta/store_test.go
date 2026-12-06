package meta

import (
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
