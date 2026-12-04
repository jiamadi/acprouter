package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFinishExportsMoveAndEditsAsOnePatch(t *testing.T) {
	t.Run("whiteout", func(t *testing.T) { testExportMove(t, false) })
	t.Run("FUSE", func(t *testing.T) {
		if err := Check(); err != nil {
			t.Skipf("fuse-overlayfs unavailable: %v", err)
		}
		testExportMove(t, true)
	})
}

func testExportMove(t *testing.T, fuse bool) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required to verify the exported patch")
	}
	real, overlay, patches := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", patches)
	w := &Workspace{Real: real, source: real, Mount: overlay, upper: overlay}
	write := func(root, name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(real, "daemon.go", "package main\n")
	write(real, "README.md", "before")
	write(real, "empty", "")
	if fuse {
		var err error
		w, err = Open(context.Background(), real)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := w.Close(); err != nil {
				t.Error(err)
			}
		})
		overlay = w.Mount
	}
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	target := "cmd/路由 daemon/daemon.go"
	if fuse {
		if err := os.MkdirAll(filepath.Join(overlay, filepath.Dir(target)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(overlay, "daemon.go"), filepath.Join(overlay, target)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(overlay, "empty")); err != nil {
			t.Fatal(err)
		}
	} else {
		write(overlay, ".wh.daemon.go", "")
		write(overlay, ".wh.empty", "")
		write(overlay, target, "package main\n")
	}
	write(overlay, "README.md", "after")
	write(overlay, "new empty", "")
	callback := func(path, content string) error {
		t.Fatalf("unexpected writeback for %s", path)
		return nil
	}
	if err := w.Finish(turn, false, callback); err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join(patches, "*.patch")
	if entries, err := filepath.Glob(pattern); err != nil || len(entries) != 0 {
		t.Fatalf("cancelled turn exported a patch: %v, %v", entries, err)
	}
	err = w.Finish(turn, true, callback)
	paths, globErr := filepath.Glob(pattern)
	if globErr != nil || err == nil || len(paths) != 1 || !strings.Contains(err.Error(), paths[0]) {
		t.Fatalf("expected patch path in writeback result, got %v (files %v, glob error %v)", err, paths, globErr)
	}
	if _, err := os.Stat(filepath.Join(real, "daemon.go")); err != nil {
		t.Fatalf("source changed before review: %v", err)
	}
	apply := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", append([]string{"apply"}, append(args, paths[0])...)...)
		cmd.Dir = real
		return cmd.CombinedOutput()
	}
	write(real, "README.md", "concurrent change")
	if out, err := apply("--check"); err == nil {
		t.Fatalf("patch accepted a changed preimage: %s", out)
	}
	write(real, "README.md", "before")
	if out, err := apply(); err != nil {
		t.Fatalf("git apply: %v\n%s", err, out)
	}
	for path, want := range map[string]string{target: "package main\n", "README.md": "after", "new empty": ""} {
		if data, err := os.ReadFile(filepath.Join(real, path)); err != nil || string(data) != want {
			t.Fatalf("%s: got %q, %v; want %q", path, data, err, want)
		}
	}
	for _, path := range []string{"daemon.go", "empty"} {
		if _, err := os.Stat(filepath.Join(real, path)); !os.IsNotExist(err) {
			t.Fatalf("%s should have been removed: %v", path, err)
		}
	}
}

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

func TestFinishHandlesConcurrentTextWrite(t *testing.T) {
	for _, tc := range []struct {
		name, saved string
	}{
		{name: "same content", saved: "agent edit\n"},
		{name: "different content", saved: "editor edit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			real, overlay, patches := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("TMPDIR", patches)
			w := &Workspace{Real: real, source: real, Mount: overlay, upper: overlay, refresh: make(map[string]bool)}
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0644); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(real, "main.go")
			write(path, "before\n")
			turn, err := w.Begin()
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(overlay, "main.go"), "agent edit\n")
			replacement := filepath.Join(real, "replacement")
			write(replacement, tc.saved)
			if err := os.Rename(replacement, path); err != nil {
				t.Fatal(err)
			}
			err = w.Finish(turn, true, func(path, content string) error {
				t.Fatalf("unexpected writeback for %s", path)
				return nil
			})
			if tc.saved == "agent edit\n" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			files, globErr := filepath.Glob(filepath.Join(patches, "*.patch"))
			if globErr != nil || err == nil || len(files) != 1 || !strings.Contains(err.Error(), files[0]) {
				t.Fatalf("expected a conflict patch, got %v, %v, %v", err, files, globErr)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != tc.saved {
				t.Fatalf("concurrent edit changed: %q, %v", data, err)
			}
			if data, err := os.ReadFile(files[0]); err != nil ||
				!strings.Contains(string(data), "-editor edit\n+agent edit\n") {
				t.Fatalf("patch must show both versions: %q, %v", data, err)
			}
		})
	}
}
