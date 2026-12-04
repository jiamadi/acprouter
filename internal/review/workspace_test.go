package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenKeyedDeterministicAndFallback(t *testing.T) {
	if err := Check(); err != nil {
		t.Skipf("fuse-overlayfs unavailable: %v", err)
	}

	realDir := t.TempDir()
	ctx := context.Background()
	key := t.Name() + "-sess\x00antigravity"

	w1, err := OpenKeyed(ctx, realDir, key)
	if err != nil {
		t.Fatal(err)
	}
	mount1 := w1.Mount

	// Distinct keys must not collide.
	wOther, err := OpenKeyed(ctx, realDir, t.Name()+"-sess\x00codex")
	if err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}
	if wOther.Mount == mount1 {
		_ = wOther.Close()
		_ = w1.Close()
		t.Fatalf("distinct keys reused same mount: %s", mount1)
	}
	if err := wOther.Close(); err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}

	// Opening the same key while w1 still holds the lock falls back cleanly.
	wFallback, err := OpenKeyed(ctx, realDir, key)
	if err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}
	if wFallback.Mount == mount1 {
		_ = wFallback.Close()
		_ = w1.Close()
		t.Fatalf("concurrent open reused locked mount: %s", mount1)
	}
	if err := wFallback.Close(); err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}

	if err := w1.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening after close must reuse the exact same mount path.
	wReopened, err := OpenKeyed(ctx, realDir, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := wReopened.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if wReopened.Mount != mount1 {
		t.Fatalf("reopened mount = %q, want %q", wReopened.Mount, mount1)
	}
}

func TestOpenKeyedCleansStaleDirectory(t *testing.T) {
	if err := Check(); err != nil {
		t.Skipf("fuse-overlayfs unavailable: %v", err)
	}

	realDir := t.TempDir()
	key := t.Name() + "-stale\x00codex"
	sum := sha256.Sum256([]byte(key))
	id := hex.EncodeToString(sum[:8])
	staleDir := filepath.Join(os.TempDir(), fmt.Sprintf("acprouter-%d", os.Getuid()), id)
	staleFile := filepath.Join(staleDir, "upper", "leftover.txt")
	if err := os.MkdirAll(filepath.Dir(staleFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleFile, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}

	w, err := OpenKeyed(context.Background(), realDir, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}()

	if _, err := os.Stat(filepath.Join(w.Mount, "leftover.txt")); err == nil {
		t.Fatalf("stale upper file leaked into new mount %s", w.Mount)
	}
}
