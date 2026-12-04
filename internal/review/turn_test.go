package review

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFinishSkipsBinaryWithDifferentPermissions(t *testing.T) {
	real, overlay := t.TempDir(), t.TempDir()
	w := &Workspace{Real: real, source: real, Mount: overlay, upper: overlay, refresh: make(map[string]bool)}
	for _, root := range []string{real, overlay} {
		if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(real, "bin", "acprouter")
	if err := os.WriteFile(binary, []byte("\x7fELF\x00old"), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	built := filepath.Join(overlay, "bin", "acprouter")
	if err := os.WriteFile(built, []byte("\x7fELF\x00new"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(built, 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, "main.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var writes []string
	err = w.Finish(turn, true, func(path, content string) error {
		writes = append(writes, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 || writes[0] != filepath.Join(real, "main.go") {
		t.Fatalf("writeback paths = %v, want only main.go", writes)
	}
}
