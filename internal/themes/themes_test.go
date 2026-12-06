package themes

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAllMergesCustomTheme(t *testing.T) {
	dir := t.TempDir()
	custom := `{"id":"my-custom","name":"My Custom","ui":{"bg":"#111111"},"xterm":{"background":"#111111"}}`
	if err := os.WriteFile(filepath.Join(dir, "my-custom.json"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	list := LoadAll(dir)
	foundBuiltin, foundCustom := false, false
	for _, th := range list {
		if th.ID == "gruvbox-dark" {
			foundBuiltin = true
		}
		if th.ID == "my-custom" && th.Name == "My Custom" {
			foundCustom = true
		}
	}
	if !foundBuiltin || !foundCustom {
		t.Fatalf("expected builtin and custom themes, got %+v", list)
	}
}
