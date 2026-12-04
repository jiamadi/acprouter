package review

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFinishSyncsGitWithoutSendingToReviewWriter(t *testing.T) {
	real, overlay := t.TempDir(), t.TempDir()
	w := &Workspace{Real: real, source: real, Mount: overlay, upper: overlay, refresh: make(map[string]bool)}

	for _, dir := range []string{
		filepath.Join(real, ".git", "refs", "heads"),
		filepath.Join(overlay, ".git", "refs", "heads"),
	} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, ".git", "refs", "heads", "main"), []byte("1111\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "main.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(overlay, "main.go"), []byte("package main\n// edited\n"), 0644); err != nil {
		t.Fatal(err)
	}
	objBytes := []byte{0x78, 0x01, 0x00, 0x05, 0xff}
	objRel := filepath.Join(".git", "objects", "ab", "cdef")
	if err := os.MkdirAll(filepath.Join(overlay, ".git", "objects", "ab"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, objRel), objBytes, 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, ".git", "index"), []byte("DIRC\x00\x00\x00\x02"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, ".git", "refs", "heads", "main"), []byte("2222\n"), 0644); err != nil {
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
		t.Fatalf("review writes = %v, want only main.go", writes)
	}

	gotObj, err := os.ReadFile(filepath.Join(real, objRel))
	if err != nil || !bytes.Equal(gotObj, objBytes) {
		t.Fatalf("object = %x, err=%v", gotObj, err)
	}
	info, err := os.Stat(filepath.Join(real, objRel))
	if err != nil || info.Mode().Perm() != 0444 {
		t.Fatalf("object mode = %v, err=%v", info.Mode().Perm(), err)
	}
	gotHead, err := os.ReadFile(filepath.Join(real, ".git", "refs", "heads", "main"))
	if err != nil || string(gotHead) != "2222\n" {
		t.Fatalf("refs/heads/main = %q, err=%v", gotHead, err)
	}
}

func TestFinishAppliesGitWhiteoutsAndOpaqueDirs(t *testing.T) {
	real, overlay := t.TempDir(), t.TempDir()
	w := &Workspace{Real: real, source: real, Mount: overlay, upper: overlay, refresh: make(map[string]bool)}

	for _, rel := range []string{
		filepath.Join(".git", "refs", "heads", "old"),
		filepath.Join(".git", "refs", "tags", "v1"),
		filepath.Join(".git", "refs", "tags", "v2"),
	} {
		p := filepath.Join(real, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("abc\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	whOld := filepath.Join(overlay, ".git", "refs", "heads", ".wh.old")
	if err := os.MkdirAll(filepath.Dir(whOld), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(whOld, nil, 0644); err != nil {
		t.Fatal(err)
	}

	opqTags := filepath.Join(overlay, ".git", "refs", "tags", ".wh..wh.opq")
	if err := os.MkdirAll(filepath.Dir(opqTags), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(overlay, ".git", "refs", "tags", "v1")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(opqTags, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, ".git", "refs", "tags", "v2"), []byte("def\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := w.Finish(turn, true, func(path, content string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(real, ".git", "refs", "heads", "old")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected old branch deleted, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(real, ".git", "refs", "tags", "v1")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected opaque-deleted v1 tag gone, stat err=%v", err)
	}
	gotV2, err := os.ReadFile(filepath.Join(real, ".git", "refs", "tags", "v2"))
	if err != nil || string(gotV2) != "def\n" {
		t.Fatalf("v2 = %q, err=%v", gotV2, err)
	}
}

func TestFinishDetectsExternalGitConflictAndCancelledTurn(t *testing.T) {
	real, overlay := t.TempDir(), t.TempDir()
	w := &Workspace{Real: real, source: real, Mount: overlay, upper: overlay, refresh: make(map[string]bool)}

	refReal := filepath.Join(real, ".git", "refs", "heads", "main")
	if err := os.MkdirAll(filepath.Dir(refReal), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refReal, []byte("1111\n"), 0644); err != nil {
		t.Fatal(err)
	}

	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	refOverlay := filepath.Join(overlay, ".git", "refs", "heads", "main")
	if err := os.MkdirAll(filepath.Dir(refOverlay), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refOverlay, []byte("2222\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Cancelled turn must not touch real/.git.
	if err := w.Finish(turn, false, func(path, content string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(refReal); string(got) != "1111\n" {
		t.Fatalf("cancelled turn modified real ref: %q", got)
	}

	// External update to real/.git during turn must trigger conflict error.
	if err := os.WriteFile(refReal, []byte("3333\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := w.Finish(turn, true, func(path, content string) error { return nil }); err == nil {
		t.Fatal("expected conflict error when real/.git changed during turn")
	}
	if got, _ := os.ReadFile(refReal); string(got) != "3333\n" {
		t.Fatalf("conflict overwrote real ref: %q", got)
	}
}

func TestOpenGitAddCommitAndRefreshInOverlay(t *testing.T) {
	if err := Check(); err != nil {
		t.Skipf("fuse-overlayfs unavailable: %v", err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}

	realDir := t.TempDir()
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit(realDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(realDir, "README.md"), []byte("init\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(realDir, "add", "README.md")
	runGit(realDir, "commit", "-m", "initial")

	w, err := Open(context.Background(), realDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}()

	applyWrite := func(path, content string) error {
		if strings.Contains(path, string(filepath.Separator)+".git") {
			t.Fatalf("unexpected .git path sent to review writer: %s", path)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(content), 0644)
	}

	// Turn 1: edit code + git add + git commit in mount.
	turn1, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Mount, "feature.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(w.Mount, "add", "feature.txt")
	runGit(w.Mount, "commit", "-m", "add feature")
	if err := w.Finish(turn1, true, applyWrite); err != nil {
		t.Fatal(err)
	}

	if msg := runGit(realDir, "log", "-1", "--pretty=%s"); msg != "add feature" {
		t.Fatalf("real repo HEAD = %q, want add feature", msg)
	}
	if status := runGit(realDir, "status", "--short"); status != "" {
		t.Fatalf("real repo status = %q, want clean", status)
	}

	// Turn 2: cancelled branch creation must not leak to realDir and should roll back on next Begin.
	turn2, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	runGit(w.Mount, "branch", "temp-branch")
	if err := w.Finish(turn2, false, applyWrite); err != nil {
		t.Fatal(err)
	}
	if branches := runGit(realDir, "branch", "--list", "temp-branch"); branches != "" {
		t.Fatalf("cancelled branch leaked to realDir: %q", branches)
	}

	// External commit in realDir between turns must be visible in w.Mount on Turn 3.
	runGit(realDir, "commit", "--allow-empty", "-m", "external")
	turn3, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if branches := runGit(w.Mount, "branch", "--list", "temp-branch"); branches != "" {
		t.Fatalf("cancelled branch not rolled back in mount: %q", branches)
	}
	if msg, err := exec.Command("git", "-C", w.Mount, "log", "-1", "--pretty=%s").CombinedOutput(); err != nil || strings.TrimSpace(string(msg)) != "external" {
		sha := runGit(realDir, "rev-parse", "HEAD")
		objSub := filepath.Join(".git", "objects", sha[:2], sha[2:])
		_, realStatErr := os.Stat(filepath.Join(realDir, objSub))
		_, mountStatErr := os.Stat(filepath.Join(w.Mount, objSub))
		_, upperStatErr := os.Stat(filepath.Join(w.upper, objSub))
		t.Fatalf("mount HEAD after Begin = %q (err=%v); sha=%s realStat=%v mountStat=%v upperStat=%v",
			strings.TrimSpace(string(msg)), err, sha, realStatErr, mountStatErr, upperStatErr)
	}

	runGit(w.Mount, "branch", "kept")
	runGit(w.Mount, "branch", "-D", "kept")
	if err := w.Finish(turn3, true, applyWrite); err != nil {
		t.Fatal(err)
	}
	if branches := runGit(realDir, "branch", "--list", "kept"); branches != "" {
		t.Fatalf("deleted branch still exists in realDir: %q", branches)
	}
}
