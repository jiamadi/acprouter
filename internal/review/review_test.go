package review_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/review"
)

func TestFinishSyncsGitWithoutSendingToReviewWriter(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	real := t.TempDir()

	for _, dir := range []string{
		filepath.Join(real, ".git", "refs", "heads"),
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

	w := openWorkspace(t, real)
	overlay := w.Mount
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
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0444 {
		t.Fatalf("object mode = %v, want 0444", info.Mode().Perm())
	}
	gotHead, err := os.ReadFile(filepath.Join(real, ".git", "refs", "heads", "main"))
	if err != nil || string(gotHead) != "2222\n" {
		t.Fatalf("refs/heads/main = %q, err=%v", gotHead, err)
	}
}

func TestFinishAppliesGitRefDeletions(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	real := t.TempDir()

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

	w := openWorkspace(t, real)
	overlay := w.Mount
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(overlay, ".git", "refs", "heads", "old")); err != nil {
		t.Fatal(err)
	}
	tags := filepath.Join(overlay, ".git", "refs", "tags")
	if err := os.Remove(filepath.Join(tags, "v1")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tags, "v2"), []byte("def\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := w.Finish(turn, true, func(path, content string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(real, ".git", "refs", "heads", "old")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected old branch deleted, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(real, ".git", "refs", "tags", "v1")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected v1 tag deleted, stat err=%v", err)
	}
	gotV2, err := os.ReadFile(filepath.Join(real, ".git", "refs", "tags", "v2"))
	if err != nil || string(gotV2) != "def\n" {
		t.Fatalf("v2 = %q, err=%v", gotV2, err)
	}
}

func TestFinishDetectsExternalGitConflictAndCancelledTurn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	real := t.TempDir()

	refReal := filepath.Join(real, ".git", "refs", "heads", "main")
	if err := os.MkdirAll(filepath.Dir(refReal), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refReal, []byte("1111\n"), 0644); err != nil {
		t.Fatal(err)
	}

	w := openWorkspace(t, real)
	overlay := w.Mount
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

	// Cancelled turns must not modify the real repository's .git.
	if err := w.Finish(turn, false, func(path, content string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(refReal); string(got) != "1111\n" {
		t.Fatalf("cancelled turn modified real ref: %q", got)
	}

	// Concurrent external edits to real .git during a turn must trigger a conflict error instead of silently overwriting.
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
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	if err := review.Check(); err != nil {
		t.Skipf("review workspace unavailable: %v", err)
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

	w, err := review.Open(context.Background(), realDir)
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

	// Turn 1: edit code, git add, and git commit inside the mount.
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

	// Turn 2: a cancelled branch creation must not leak to the real repo and must roll back on the next Begin.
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

	// External commits in the real directory between turns must become visible inside the mount on turn 3.
	runGit(realDir, "commit", "--allow-empty", "-m", "external")
	turn3, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if branches := runGit(w.Mount, "branch", "--list", "temp-branch"); branches != "" {
		t.Fatalf("cancelled branch not rolled back in mount: %q", branches)
	}
	if msg, err := exec.Command("git", "-C", w.Mount, "log", "-1", "--pretty=%s").CombinedOutput(); err != nil || strings.TrimSpace(string(msg)) != "external" {
		t.Fatalf("mount HEAD after Begin = %q, error = %v", strings.TrimSpace(string(msg)), err)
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

func TestToClientMapsPaths(t *testing.T) {
	mount := "/tmp/acprouter-1/view/acp-router"
	real := "/home/yu/go/src/github.com/jiamadi/acp-router"

	cases := []struct {
		name  string
		input acp.Object
		want  acp.Object
	}{
		{
			name:  "exact cwd and path",
			input: acp.Object{"cwd": acp.Raw(mount + "/sub"), "path": acp.Raw(mount)},
			want:  acp.Object{"cwd": acp.Raw(real + "/sub"), "path": acp.Raw(real)},
		},
		{
			name:  "file uri and localhost uri",
			input: acp.Object{"uri": acp.Raw("file://" + mount + "/a.go")},
			want:  acp.Object{"uri": acp.Raw("file://" + real + "/a.go")},
		},
		{
			name:  "localhost uri",
			input: acp.Object{"uri": acp.Raw("file://localhost" + mount + "/a.go")},
			want:  acp.Object{"uri": acp.Raw("file://localhost" + real + "/a.go")},
		},
		{
			name:  "uri as plain path",
			input: acp.Object{"uri": acp.Raw(mount + "/a.go")},
			want:  acp.Object{"uri": acp.Raw(real + "/a.go")},
		},
		{
			name:  "embedded text and backtick text",
			input: acp.Object{"text": acp.Raw("See " + mount + "/main.go and `" + mount + "/x.go`;done")},
			want:  acp.Object{"text": acp.Raw("See " + real + "/main.go and `" + real + "/x.go`;done")},
		},
		{
			name:  "non text title and content string",
			input: acp.Object{"title": acp.Raw("Editing " + mount + "/a.go"), "content": acp.Raw("Do " + mount + "/a")},
			want:  acp.Object{"title": acp.Raw("Editing " + real + "/a.go"), "content": acp.Raw("Do " + real + "/a")},
		},
		{
			name:  "nested arrays and mcpServers args leak",
			input: acp.Object{"mcpServers": acp.Raw([]map[string]any{{"args": []string{"--cwd", mount + "/x"}}})},
			want:  acp.Object{"mcpServers": acp.Raw([]map[string]any{{"args": []string{"--cwd", real + "/x"}}})},
		},
		{
			name:  "toolCall locations",
			input: acp.Object{"toolCall": acp.Raw(map[string]any{"locations": []map[string]any{{"path": mount + "/a.go"}}})},
			want:  acp.Object{"toolCall": acp.Raw(map[string]any{"locations": []map[string]any{{"path": real + "/a.go"}}})},
		},
		{
			name:  "sibling prefix not mapped",
			input: acp.Object{"text": acp.Raw("path " + mount + "-evil/file")},
			want:  acp.Object{"text": acp.Raw("path " + mount + "-evil/file")},
		},
		{
			name:  "unrelated untouched",
			input: acp.Object{"text": acp.Raw("hello"), "n": acp.Raw(3)},
			want:  acp.Object{"text": acp.Raw("hello"), "n": acp.Raw(3)},
		},
		{
			name:  "embedded file uri in text",
			input: acp.Object{"text": acp.Raw("see file://" + mount + "/a.go here")},
			want:  acp.Object{"text": acp.Raw("see file://" + real + "/a.go here")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (&review.Workspace{Mount: mount, Real: real}).ToClient(tc.input)
			for k, wantRaw := range tc.want {
				if string(got[k]) != string(wantRaw) {
					t.Errorf("%s: got %s, want %s", k, got[k], wantRaw)
				}
			}
		})
	}
}

func TestToClientAlsoMapsSource(t *testing.T) {
	alias := filepath.Join(t.TempDir(), "alias")
	source := t.TempDir()
	if err := os.Symlink(source, alias); err != nil {
		t.Fatal(err)
	}
	w := openWorkspace(t, alias)
	params := acp.Object{"cwd": acp.Raw(source + "/x")}
	got := w.ToClient(params)
	if acp.Decode[string](got["cwd"]) != alias+"/x" {
		t.Fatalf("got %s, want path under %s", got["cwd"], alias)
	}
}

func TestRewriteTextAcrossAllSplits(t *testing.T) {
	w := &review.Workspace{
		Real:  "/home/yu/proj/acprouter",
		Mount: "/tmp/acprouter-3626616242/view/acprouter",
	}
	input := "See [a](file://" + w.Mount + "/main.go#L1-L2), " +
		"`" + w.Mount + "/x.go`, " +
		"file://localhost" + w.Mount + "/y.go, " +
		"sibling " + w.Mount + "-evil/z.go, " +
		"nested /other" + w.Mount + "/k.go, " +
		"and bare " + w.Mount
	want := "See [a](file://" + w.Real + "/main.go#L1-L2), " +
		"`" + w.Real + "/x.go`, " +
		"file://localhost" + w.Real + "/y.go, " +
		"sibling " + w.Mount + "-evil/z.go, " +
		"nested /other" + w.Mount + "/k.go, " +
		"and bare " + w.Real

	for split := range len(input) + 1 {
		v1, tail := w.RewriteText("", input[:split], false)
		prev := review.NextLookbehind("", v1)
		v2, rem := w.RewriteText(prev, tail+input[split:], true)
		if rem != "" {
			t.Fatalf("split %d: unexpected remaining tail %q", split, rem)
		}
		if v1+v2 != want {
			t.Fatalf("split %d:\n got: %q\nwant: %q", split, v1+v2, want)
		}
	}

	// Verify that splitting into 3-byte chunks still produces output identical to the original text.
	var out, prev, tail string
	for i := 0; i < len(input); i += 3 {
		end := min(i+3, len(input))
		v, nextTail := w.RewriteText(prev, tail+input[i:end], false)
		out += v
		prev = review.NextLookbehind(prev, v)
		tail = nextTail
	}
	v, rem := w.RewriteText(prev, tail, true)
	if rem != "" {
		t.Fatalf("final tail = %q", rem)
	}
	if out+v != want {
		t.Fatalf("3-byte chunks:\n got: %q\nwant: %q", out+v, want)
	}
}

func TestFinishWritesMoveAsAdditionAndClear(t *testing.T) {
	real := t.TempDir()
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
	if err := os.Chmod(filepath.Join(real, "README.md"), 0600); err != nil {
		t.Fatal(err)
	}
	write(real, "empty", "")
	w := openWorkspace(t, real)
	overlay := w.Mount
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	target := "cmd/路由 daemon/daemon.go"
	if err := os.MkdirAll(filepath.Join(overlay, filepath.Dir(target)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(overlay, "daemon.go"), filepath.Join(overlay, target)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(overlay, "empty")); err != nil {
		t.Fatal(err)
	}
	write(overlay, "README.md", "after")
	if err := os.Chmod(filepath.Join(overlay, "README.md"), 0664); err != nil {
		t.Fatal(err)
	}
	write(overlay, "new empty", "")
	callback := func(path, content string) error {
		t.Fatalf("unexpected writeback for %s", path)
		return nil
	}
	if err := w.Finish(turn, false, callback); err != nil {
		t.Fatal(err)
	}
	var writes []string
	if err := w.Finish(turn, true, func(path, content string) error {
		rel, err := filepath.Rel(real, path)
		if err != nil {
			return err
		}
		writes = append(writes, rel)
		write(real, rel, content)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(writes, "|"); got != "README.md|"+target+"|new empty" {
		t.Fatalf("writebacks: %s", got)
	}
	for path, want := range map[string]string{target: "package main\n", "README.md": "after", "new empty": ""} {
		if data, err := os.ReadFile(filepath.Join(real, path)); err != nil || string(data) != want {
			t.Fatalf("%s: got %q, %v; want %q", path, data, err, want)
		}
	}
	for _, deleted := range []string{"daemon.go", "empty"} {
		if _, err := os.Lstat(filepath.Join(real, deleted)); !os.IsNotExist(err) {
			t.Fatalf("%s: expected real file deleted, got err=%v", deleted, err)
		}
	}
	if info, err := os.Stat(filepath.Join(real, "README.md")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected original README permissions, got %v, %v", info, err)
	}

	// If the user later restores a deleted file externally, the next Begin syncs it back into the mount.
	write(real, "daemon.go", "restored\n")
	turn2, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(overlay, "daemon.go")); err != nil || string(data) != "restored\n" {
		t.Fatalf("restored daemon.go in mount = %q, %v", data, err)
	}
	if err := w.Finish(turn2, true, callback); err != nil {
		t.Fatal(err)
	}
}

func TestFinishSynchronizesBinaryWithoutReviewAndPreservesPermissions(t *testing.T) {
	real := t.TempDir()
	if err := os.Mkdir(filepath.Join(real, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(real, "bin", "acprouter")
	if err := os.WriteFile(binary, []byte("\x7fELF\x00old"), 0700); err != nil {
		t.Fatal(err)
	}
	w := openWorkspace(t, real)
	overlay := w.Mount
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
	if got, err := os.ReadFile(binary); err != nil || string(got) != "\x7fELF\x00new" {
		t.Fatalf("binary writeback = %q, %v", got, err)
	}
	if info, err := os.Stat(binary); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("binary mode = %v, %v", info, err)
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
			real, patches := t.TempDir(), t.TempDir()
			t.Setenv("TMPDIR", patches)
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0644); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(real, "main.go")
			write(path, "before\n")
			w := openWorkspace(t, real)
			overlay := w.Mount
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

func TestOpenKeyedDeterministicAndFallback(t *testing.T) {
	if err := review.Check(); err != nil {
		t.Skipf("review workspace unavailable: %v", err)
	}

	realDir := t.TempDir()
	ctx := context.Background()
	key := t.Name() + "-sess\x00antigravity"

	w1, err := review.OpenKeyed(ctx, realDir, key)
	if err != nil {
		t.Fatal(err)
	}
	mount1 := w1.Mount

	// Distinct keys must not map to the same mount directory.
	wOther, err := review.OpenKeyed(ctx, realDir, t.Name()+"-sess\x00codex")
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

	// Opening the same key while w1 still holds the lock must cleanly fall back to a temporary directory.
	wFallback, err := review.OpenKeyed(ctx, realDir, key)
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

	// Reopening the same key after closing must reuse the exact same mount path.
	wReopened, err := review.OpenKeyed(ctx, realDir, key)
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
	if err := review.Check(); err != nil {
		t.Skipf("review workspace unavailable: %v", err)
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

	w, err := review.OpenKeyed(context.Background(), realDir, key)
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

func openWorkspace(t *testing.T, cwd string) *review.Workspace {
	t.Helper()
	if err := review.Check(); err != nil {
		t.Skipf("review workspace unavailable: %v", err)
	}
	w, err := review.Open(context.Background(), cwd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	return w
}

func TestFinishSynchronizesNestedGitBranch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	root := t.TempDir()
	nested := filepath.Join(root, "idd-go")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	save := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(nested, "version.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		run(nested, "add", "version.txt")
		run(nested, "commit", "-m", content)
	}
	run(nested, "init", "-b", "main")
	save("main")
	obsolete := filepath.Join(nested, "recommend", "obsolete.txt")
	if err := os.Mkdir(filepath.Dir(obsolete), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(obsolete, []byte("main only"), 0600); err != nil {
		t.Fatal(err)
	}
	run(nested, "add", "recommend/obsolete.txt")
	run(nested, "commit", "-m", "add obsolete file")
	run(nested, "switch", "-c", "feature")
	run(nested, "rm", "recommend/obsolete.txt")
	save("feature")
	run(nested, "switch", "main")

	w := openWorkspace(t, root)
	mounted := filepath.Join(w.Mount, "idd-go")
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	run(mounted, "switch", "feature")
	external := filepath.Join(nested, "external.txt")
	if err := os.WriteFile(external, []byte("staged outside FUSE"), 0600); err != nil {
		t.Fatal(err)
	}
	run(nested, "add", "external.txt")
	if err := w.Finish(turn, true, func(path, _ string) error {
		t.Fatalf("wrote %s after a real staging conflict", path)
		return nil
	}); err == nil || !strings.Contains(err.Error(), "staged entries changed") {
		t.Fatalf("expected staging conflict, got %v", err)
	}
	if branch := run(nested, "branch", "--show-current"); branch != "main" {
		t.Fatalf("conflicted checkout changed the branch to %q", branch)
	}
	run(nested, "restore", "--staged", "external.txt")
	if err := os.Remove(external); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(nested, ".git", "index")
	cacheTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(index, cacheTime, cacheTime); err != nil {
		t.Fatal(err)
	}
	applyWrite := func(path, content string) error {
		if strings.Contains(path, string(filepath.Separator)+".git") {
			t.Fatalf("unexpected .git path sent to review writer: %s", path)
		}
		if content == "" {
			return os.Remove(path)
		}
		return os.WriteFile(path, []byte(content), 0600)
	}
	if err := w.Finish(turn, true, applyWrite); err != nil {
		t.Fatal(err)
	}
	if branch := run(nested, "branch", "--show-current"); branch != "feature" {
		t.Fatalf("real branch = %q", branch)
	}
	if data, err := os.ReadFile(filepath.Join(nested, "version.txt")); err != nil || string(data) != "feature" {
		t.Fatalf("real checkout: %q, %v", data, err)
	}
	if _, err := os.Stat(obsolete); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("checkout should delete obsolete.txt: %v", err)
	}
	if status := run(nested, "status", "--porcelain"); status != "" {
		t.Fatalf("real checkout is dirty: %s", status)
	}

	turn, err = w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mounted, "version.txt"), []byte("agent change"), 0600); err != nil {
		t.Fatal(err)
	}
	run(nested, "switch", "main")
	err = w.Finish(turn, true, func(path, _ string) error {
		t.Fatalf("wrote to %s after conflicting branch switch", path)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "review the conflict patch") {
		t.Fatalf("expected conflict patch error, got %v", err)
	}

	// Next Begin syncs the new real HEAD even when an earlier isolated conflict exists,
	// and protects .git if the agent also modifies .git while real HEAD moves.
	turn, err = w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if branch := run(mounted, "branch", "--show-current"); branch != "main" {
		t.Fatalf("mounted branch after Begin = %q, want main", branch)
	}
	run(mounted, "add", "version.txt")
	run(nested, "switch", "feature")
	if err := w.Finish(turn, true, applyWrite); err == nil || !strings.Contains(err.Error(), "real Git HEAD changed") {
		t.Fatalf("expected .git HEAD conflict when both sides modified .git, got %v", err)
	}
}

func TestFinishExpandsRemovedDirectoryIntoFileChanges(t *testing.T) {
	real := t.TempDir()
	path := filepath.Join("recommend", "nested", "main.go")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(real, path)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, path), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	w := openWorkspace(t, real)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(w.Mount, "recommend")); err != nil {
		t.Fatal(err)
	}
	err = w.Finish(turn, true, func(got, content string) error {
		t.Fatalf("unexpected text writeback for deleted %s", got)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(real, path)); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed from real workspace, got err=%v", path, err)
	}
}

func TestBeginRefreshesExternalWorkspaceEdits(t *testing.T) {
	real := t.TempDir()
	writeFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	grpcReal := filepath.Join(real, "pkg", "grpc.go")
	goneReal := filepath.Join(real, "gone.go")
	keptReal := filepath.Join(real, "kept.go")
	roReal := filepath.Join(real, "readonly.txt")
	writeFile(grpcReal, "old grpc\n")
	writeFile(goneReal, "will be deleted\n")
	writeFile(keptReal, "original kept\n")
	writeFile(roReal, "ro v1\n")
	if err := os.Chmod(roReal, 0444); err != nil {
		t.Fatal(err)
	}

	w := openWorkspace(t, real)

	// Turn 1: read lower files through the FUSE mount before modifying them externally,
	// and produce a conflict on kept.go so its isolated upper copy is preserved (not marked for refresh).
	turn1, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "pkg", "grpc.go")); err != nil || string(data) != "old grpc\n" {
		t.Fatalf("turn1 grpc.go = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "gone.go")); err != nil || string(data) != "will be deleted\n" {
		t.Fatalf("turn1 gone.go = %q, %v", data, err)
	}
	writeFile(filepath.Join(w.Mount, "kept.go"), "isolated upper\n")
	writeFile(keptReal, "conflict kept\n")
	if err := w.Finish(turn1, true, func(path, _ string) error {
		t.Fatalf("unexpected writeback on conflict: %s", path)
		return nil
	}); err == nil {
		t.Fatal("expected conflict error on kept.go")
	}

	// Simulate external editor/git changes directly in the real workspace between turns.
	writeFile(grpcReal, "new grpc v1\n")
	if err := os.Chmod(roReal, 0644); err != nil {
		t.Fatal(err)
	}
	writeFile(roReal, "ro v2\n")
	if err := os.Chmod(roReal, 0444); err != nil {
		t.Fatal(err)
	}
	writeFile(filepath.Join(real, "added", "new.go"), "package added\n")
	if err := os.Remove(goneReal); err != nil {
		t.Fatal(err)
	}
	writeFile(keptReal, "external kept\n")

	turn2, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "pkg", "grpc.go")); err != nil || string(data) != "new grpc v1\n" {
		t.Fatalf("turn2 grpc.go = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "readonly.txt")); err != nil || string(data) != "ro v2\n" {
		t.Fatalf("turn2 readonly.txt = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "added", "new.go")); err != nil || string(data) != "package added\n" {
		t.Fatalf("turn2 added/new.go = %q, %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(w.Mount, "gone.go")); !os.IsNotExist(err) {
		t.Fatalf("turn2 expected gone.go removed from mount, got err=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "kept.go")); err != nil || string(data) != "isolated upper\n" {
		t.Fatalf("turn2 isolated upper edit overwritten: %q, %v", data, err)
	}
	if err := w.Finish(turn2, true, func(path, _ string) error {
		t.Fatalf("unexpected writeback for externally synced files: %s", path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Turn 3: subsequent external edits/deletions on already-refreshed files also stay in sync.
	writeFile(grpcReal, "new grpc v2\n")
	if err := os.Remove(filepath.Join(real, "added", "new.go")); err != nil {
		t.Fatal(err)
	}
	turn3, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "pkg", "grpc.go")); err != nil || string(data) != "new grpc v2\n" {
		t.Fatalf("turn3 grpc.go = %q, %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(w.Mount, "added", "new.go")); !os.IsNotExist(err) {
		t.Fatalf("turn3 expected added/new.go removed from mount, got err=%v", err)
	}
	if err := w.Finish(turn3, true, func(path, _ string) error {
		t.Fatalf("unexpected writeback on turn3: %s", path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFinishIgnoresUnmodifiedSubrepoHeadChange(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	root := t.TempDir()
	pkg2 := filepath.Join(root, "pkg2")
	tv60 := filepath.Join(root, "tv60http")
	for _, dir := range []string{pkg2, tv60} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commitFile := func(dir, name, content, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		run(dir, "add", name)
		run(dir, "commit", "-m", msg)
	}

	run(pkg2, "init", "-b", "main")
	commitFile(pkg2, "pkg.go", "package pkg2 // main\n", "main")
	run(pkg2, "switch", "-c", "feature")
	commitFile(pkg2, "pkg.go", "package pkg2 // feature\n", "feature")
	run(pkg2, "switch", "main")

	run(tv60, "init", "-b", "main")
	commitFile(tv60, "app.go", "package main\n", "init")

	w := openWorkspace(t, root)
	turn1, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Mount, "tv60http", "app.go"), []byte("package main\n// updated\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// External branch switch in unrelated pkg2 must not block tv60http writeback.
	run(pkg2, "switch", "feature")

	var written []string
	if err := w.Finish(turn1, true, func(path, content string) error {
		written = append(written, path)
		return os.WriteFile(path, []byte(content), 0644)
	}); err != nil {
		t.Fatalf("Finish failed due to unrelated subrepo switch: %v", err)
	}
	wantPath := filepath.Join(tv60, "app.go")
	if len(written) != 1 || written[0] != wantPath {
		t.Fatalf("written = %v, want [%s]", written, wantPath)
	}

	// Next Begin brings pkg2's new branch and files into the FUSE mount.
	turn2, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(w.Mount, "pkg2", "pkg.go")); err != nil || string(data) != "package pkg2 // feature\n" {
		t.Fatalf("mounted pkg2/pkg.go = %q, %v", data, err)
	}
	if err := w.Finish(turn2, true, func(path, _ string) error {
		t.Fatalf("unexpected writeback: %s", path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFinishMergesConcurrentNonOverlappingEdits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	repo := t.TempDir()
	patches := t.TempDir()
	t.Setenv("TMPDIR", patches)

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}

	baseLines := "line1\nline2\nline3\nline4\nline5\nline6\nline7\n"
	run("init", "-b", "main")
	write(filepath.Join(repo, "clean.txt"), baseLines)
	write(filepath.Join(repo, "dirty.txt"), baseLines)
	run("add", "clean.txt", "dirty.txt")
	run("commit", "-m", "initial")

	// Make dirty.txt already modified before Begin so base comes from dirty snapshot rather than HEAD.
	dirtyBase := "line1\nline2_pre\nline3\nline4\nline5\nline6\nline7\n"
	write(filepath.Join(repo, "dirty.txt"), dirtyBase)

	w := openWorkspace(t, repo)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	// Non-overlapping edits on both clean.txt and dirty.txt.
	write(filepath.Join(repo, "clean.txt"), "line1_user\nline2\nline3\nline4\nline5\nline6\nline7\n")
	write(filepath.Join(w.Mount, "clean.txt"), "line1\nline2\nline3\nline4\nline5\nline6\nline7_agent\n")

	write(filepath.Join(repo, "dirty.txt"), "line1_user\nline2_pre\nline3\nline4\nline5\nline6\nline7\n")
	write(filepath.Join(w.Mount, "dirty.txt"), "line1\nline2_pre\nline3\nline4\nline5\nline6\nline7_agent\n")

	// Overlapping edit on conflict.txt must still export a conflict patch and leave real untouched.
	write(filepath.Join(repo, "conflict.txt"), "base\n")
	run("add", "conflict.txt")
	run("commit", "-m", "add conflict")

	// Re-run cleanly for clean+dirty merge first.
	written := make(map[string]string)
	if err := w.Finish(turn, true, func(path, content string) error {
		written[filepath.Base(path)] = content
		return os.WriteFile(path, []byte(content), 0644)
	}); err != nil {
		t.Fatalf("non-overlapping merge Finish failed: %v", err)
	}
	if want := "line1_user\nline2\nline3\nline4\nline5\nline6\nline7_agent\n"; written["clean.txt"] != want {
		t.Fatalf("merged clean.txt = %q, want %q", written["clean.txt"], want)
	}
	if want := "line1_user\nline2_pre\nline3\nline4\nline5\nline6\nline7_agent\n"; written["dirty.txt"] != want {
		t.Fatalf("merged dirty.txt = %q, want %q", written["dirty.txt"], want)
	}

	// Now verify overlapping same-line conflict falls back to conflict patch without overwriting real.
	turn2, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(repo, "conflict.txt"), "user line\n")
	write(filepath.Join(w.Mount, "conflict.txt"), "agent line\n")
	err = w.Finish(turn2, true, func(path, _ string) error {
		t.Fatalf("unexpected writeback on overlapping conflict: %s", path)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "review the conflict patch") {
		t.Fatalf("expected conflict patch error, got %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "conflict.txt")); err != nil || string(data) != "user line\n" {
		t.Fatalf("real conflict.txt modified: %q, %v", data, err)
	}
}

func TestMountSeesMidTurnRealChangesLive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	real := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(real, "same_size.txt"), "AAAA")
	write(filepath.Join(real, "grow.txt"), "short")
	write(filepath.Join(real, "shrink.txt"), "very long initial content")
	write(filepath.Join(real, "gone.txt"), "delete me")
	write(filepath.Join(real, "kept.txt"), "base")
	write(filepath.Join(real, "swap"), "was a file")
	write(filepath.Join(real, "swapdir", "old.txt"), "dir entry")
	if err := os.Symlink("target-v1", filepath.Join(real, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("git"); err == nil {
		cmd := exec.Command("git", "-C", real, "init", "-b", "main")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}

	w := openWorkspace(t, real)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	// Prime lookups, open/reads, readdir, readlink, and negative lookup mid-turn.
	for _, rel := range []string{"same_size.txt", "grow.txt", "shrink.txt", "gone.txt", "swap"} {
		if _, err := os.ReadFile(filepath.Join(w.Mount, rel)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.ReadDir(w.Mount); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(w.Mount, "link")); err != nil || target != "target-v1" {
		t.Fatalf("initial readlink = %q, %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(w.Mount, "added", "sub", "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected ENOENT before creation, got %v", err)
	}

	// Isolate one file in upper; its upper copy must stay shadowed even if real changes.
	write(filepath.Join(w.Mount, "kept.txt"), "agent overlay\n")

	// Mutate real workspace externally DURING the same turn (no Begin in between).
	write(filepath.Join(real, "same_size.txt"), "ZZZZ")
	write(filepath.Join(real, "grow.txt"), "now much longer than before")
	write(filepath.Join(real, "shrink.txt"), "tiny")
	if err := os.Remove(filepath.Join(real, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(real, "added", "sub", "new.txt"), "live addition")
	if err := os.Remove(filepath.Join(real, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target-v2", filepath.Join(real, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(real, "swap")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(real, "swap", "inside.txt"), "now a dir")
	if err := os.RemoveAll(filepath.Join(real, "swapdir")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(real, "swapdir"), "now a file")
	write(filepath.Join(real, "kept.txt"), "agent overlay\n")
	if _, err := os.Stat(filepath.Join(real, ".git")); err == nil {
		write(filepath.Join(real, ".git", "FETCH_HEAD"), "1111111111111111111111111111111111111111\tbranch 'main'\n")
	}

	checkRead := func(rel, want string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(w.Mount, rel))
		if err != nil {
			t.Fatalf("read %s mid-turn: %v", rel, err)
		}
		if string(got) != want {
			t.Fatalf("read %s = %q, want %q", rel, got, want)
		}
	}
	checkRead("same_size.txt", "ZZZZ")
	checkRead("grow.txt", "now much longer than before")
	checkRead("shrink.txt", "tiny")
	checkRead(filepath.Join("added", "sub", "new.txt"), "live addition")
	checkRead(filepath.Join("swap", "inside.txt"), "now a dir")
	checkRead("swapdir", "now a file")
	if _, err := os.Lstat(filepath.Join(w.Mount, "gone.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected gone.txt removed mid-turn, got %v", err)
	}
	if target, err := os.Readlink(filepath.Join(w.Mount, "link")); err != nil || target != "target-v2" {
		t.Fatalf("mid-turn readlink = %q, %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(real, ".git")); err == nil {
		checkRead(filepath.Join(".git", "FETCH_HEAD"), "1111111111111111111111111111111111111111\tbranch 'main'\n")
	}
	if err := w.Finish(turn, true, func(path, content string) error {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(content), 0644)
	}); err != nil {
		t.Fatalf("Finish after external mid-turn updates failed: %v", err)
	}
}

func TestOverlayCopyOnWriteIsolationAndOperations(t *testing.T) {
	real := t.TempDir()
	write := func(path, content string, perm fs.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), perm); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(real, "append.txt"), "hello", 0640)
	write(filepath.Join(real, "dir", "old.txt"), "lower child", 0644)
	write(filepath.Join(real, "mvdir", "one.txt"), "from lower", 0644)
	write(filepath.Join(real, "exec.sh"), "#!/bin/sh\necho ok-from-mount\n", 0755)

	w := openWorkspace(t, real)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	// Open with O_APPEND must preserve lower content, append inside upper, and preserve mode.
	appendMount := filepath.Join(w.Mount, "append.txt")
	f, err := os.OpenFile(appendMount, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(" world\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(appendMount); err != nil || string(got) != "hello world\n" {
		t.Fatalf("append mount = %q, %v", got, err)
	}
	if info, err := os.Stat(appendMount); err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("append mode = %v, %v", info, err)
	}
	if got, err := os.ReadFile(filepath.Join(real, "append.txt")); err != nil || string(got) != "hello" {
		t.Fatalf("real append.txt leaked: %q, %v", got, err)
	}

	// Remove and recreate a directory: old lower children must stay opaque-hidden.
	dirMount := filepath.Join(w.Mount, "dir")
	if err := os.RemoveAll(dirMount); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dirMount, 0755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dirMount, "fresh.txt"), "upper only", 0644)
	if _, err := os.Lstat(filepath.Join(dirMount, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected old.txt hidden behind opaque dir, got %v", err)
	}

	// Rename a merged directory containing both lower and upper files.
	mvMount := filepath.Join(w.Mount, "mvdir")
	write(filepath.Join(mvMount, "two.txt"), "from upper", 0644)
	renamedMount := filepath.Join(w.Mount, "mvdir2")
	if err := os.Rename(mvMount, renamedMount); err != nil {
		t.Fatalf("rename merged dir: %v", err)
	}
	if _, err := os.Lstat(mvMount); !os.IsNotExist(err) {
		t.Fatalf("old mvdir still visible: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(renamedMount, "one.txt")); err != nil || string(got) != "from lower" {
		t.Fatalf("mvdir2/one.txt = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(renamedMount, "two.txt")); err != nil || string(got) != "from upper" {
		t.Fatalf("mvdir2/two.txt = %q, %v", got, err)
	}

	// Verify script execution directly from the FUSE mount works cleanly.
	cmd := execInDir(w.Mount, "./exec.sh")
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "ok-from-mount" {
		t.Fatalf("exec inside mount = %q, %v", out, err)
	}

	// Real workspace must still be completely untouched before Finish.
	if got, err := os.ReadFile(filepath.Join(real, "dir", "old.txt")); err != nil || string(got) != "lower child" {
		t.Fatalf("real dir/old.txt altered before Finish: %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(real, "mvdir", "one.txt")); err != nil || string(got) != "from lower" {
		t.Fatalf("real mvdir/one.txt altered before Finish: %q, %v", got, err)
	}
	if err := w.Finish(turn, true, func(path, content string) error {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(content), 0644)
	}); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(real, "dir", "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected dir/old.txt deleted after Finish, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(real, "mvdir", "one.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected mvdir/one.txt deleted after Finish, got %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(real, "mvdir2", "one.txt")); err != nil || string(got) != "from lower" {
		t.Fatalf("real mvdir2/one.txt after Finish = %q, %v", got, err)
	}
}

func TestFinishGitStatusAndExternalFetchDuringTurn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	repo := filepath.Join(base, "repo")
	peer := filepath.Join(base, "peer")

	gitCmd := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "clone", remote, repo).CombinedOutput(); err != nil {
		t.Fatalf("git clone repo: %v: %s", err, out)
	}
	gitCmd(repo, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitCmd(repo, "add", "app.txt")
	gitCmd(repo, "commit", "-m", "init")
	gitCmd(repo, "push", "-u", "origin", "main")

	if out, err := exec.Command("git", "clone", "-b", "main", remote, peer).CombinedOutput(); err != nil {
		t.Fatalf("git clone peer: %v: %s", err, out)
	}

	w := openWorkspace(t, repo)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	// Agent edits a file and runs git status inside the mount (refreshing stat cache in upper/.git/index).
	if err := os.WriteFile(filepath.Join(w.Mount, "app.txt"), []byte("v1\nagent\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_ = gitCmd(w.Mount, "status", "--short")

	// Peer pushes a new commit and real repo fetches during the open turn (updating real .git/FETCH_HEAD & origin/main).
	if err := os.WriteFile(filepath.Join(peer, "remote_only.txt"), []byte("from peer\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitCmd(peer, "add", "remote_only.txt")
	gitCmd(peer, "commit", "-m", "peer commit")
	gitCmd(peer, "push", "origin", "main")
	gitCmd(repo, "fetch", "origin")

	// Mount sees external FETCH_HEAD & remote ref updates immediately, and Finish must not hit false FETCH_HEAD conflicts.
	wantHead := gitCmd(repo, "rev-parse", "origin/main")
	if gotHead := gitCmd(w.Mount, "rev-parse", "origin/main"); gotHead != wantHead {
		t.Fatalf("mount origin/main = %s, want %s", gotHead, wantHead)
	}
	var written string
	if err := w.Finish(turn, true, func(path, content string) error {
		written = path + ":" + content
		return os.WriteFile(path, []byte(content), 0644)
	}); err != nil {
		t.Fatalf("Finish after external git fetch failed: %v", err)
	}
	if !strings.Contains(written, "agent\n") {
		t.Fatalf("expected app.txt writeback, got %q", written)
	}
}

func TestOverlayConcurrentAccessSpecialPathAndGoTest(t *testing.T) {
	real := filepath.Join(t.TempDir(), "my, workspace:dir")
	if err := os.MkdirAll(real, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(real, "go.mod"), "module example.com/cowtest\n\ngo 1.21\n")
	write(filepath.Join(real, "val_test.go"), "package cowtest\nimport \"testing\"\nfunc TestVal(t *testing.T) { if Val() != 2 { t.Fatalf(\"got %d\", Val()) } }\n")
	write(filepath.Join(real, "val.go"), "package cowtest\nfunc Val() int { return 1 }\n")
	write(filepath.Join(real, "shared.txt"), "seed-0")

	w := openWorkspace(t, real)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}

	// Modify val.go in upper and run `go test` directly inside the FUSE mount (exercises compile + exec + mmap).
	write(filepath.Join(w.Mount, "val.go"), "package cowtest\nfunc Val() int { return 2 }\n")
	cmd := execInDir(w.Mount, "go", "test", ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test inside mount failed: %v: %s", err, out)
	}

	// Hammer concurrent readers/writers in mount while externally updating shared.txt in real.
	errCh := make(chan error, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i <= 40; i++ {
			if err := os.WriteFile(filepath.Join(real, "shared.txt"), []byte(fmt.Sprintf("seed-%d", i)), 0644); err != nil {
				errCh <- err
				return
			}
		}
	}()
	for g := range 4 {
		go func(id int) {
			for i := range 30 {
				if _, err := os.ReadFile(filepath.Join(w.Mount, "shared.txt")); err != nil {
					errCh <- err
					return
				}
				name := filepath.Join(w.Mount, fmt.Sprintf("worker-%d-%d.txt", id, i))
				if err := os.WriteFile(name, []byte("tmp"), 0644); err != nil {
					errCh <- err
					return
				}
				renamed := filepath.Join(w.Mount, fmt.Sprintf("worker-%d-%d.done", id, i))
				if err := os.Rename(name, renamed); err != nil {
					errCh <- err
					return
				}
				if err := os.Remove(renamed); err != nil {
					errCh <- err
					return
				}
			}
			errCh <- nil
		}(g)
	}
	<-done
	for range 4 {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent mount op failed: %v", err)
		}
	}
	select {
	case err := <-errCh:
		t.Fatalf("external writer failed: %v", err)
	default:
	}

	wantShared := "seed-40"
	if runtime.GOOS == "darwin" {
		wantShared = "seed-0"
	}
	if got, err := os.ReadFile(filepath.Join(w.Mount, "shared.txt")); err != nil || string(got) != wantShared {
		t.Fatalf("shared.txt before Finish = %q, %v; want %q", got, err, wantShared)
	}
	if err := w.Finish(turn, true, func(path, content string) error {
		return os.WriteFile(path, []byte(content), 0644)
	}); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if _, err := w.Begin(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(w.Mount, "shared.txt")); err != nil || string(got) != "seed-40" {
		t.Fatalf("shared.txt after next Begin = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(real, "val.go")); err != nil || !strings.Contains(string(got), "return 2") {
		t.Fatalf("real val.go = %q, %v", got, err)
	}
}

func TestMacCloneIsolationAndRefresh(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS APFS and FSEvents")
	}
	real := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(path, want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
		}
	}
	write(outside, "outside")
	write(filepath.Join(real, "draft.txt"), "original")
	write(filepath.Join(real, "external.txt"), "before")
	if err := os.Symlink(outside, filepath.Join(real, "external-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "draft.txt"), filepath.Join(real, "internal-link")); err != nil {
		t.Fatal(err)
	}
	w := openWorkspace(t, real)
	turn, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(w.Mount, "internal-link"), "draft")
	check(filepath.Join(real, "draft.txt"), "original")
	if _, err := os.Lstat(filepath.Join(w.Mount, "external-link")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("external symlink should be absent from the clone, got %v", err)
	}
	write(filepath.Join(real, "external.txt"), "between turns")
	check(filepath.Join(w.Mount, "external.txt"), "before")
	check(outside, "outside")
	neverWrite := func(path, _ string) error {
		t.Fatalf("unexpected Review write for %s", path)
		return nil
	}
	if err := w.Finish(turn, false, neverWrite); err != nil {
		t.Fatal(err)
	}
	next, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(w.Mount, "draft.txt"), "draft")
	check(filepath.Join(w.Mount, "external.txt"), "between turns")
	nested := filepath.Join(w.Mount, "new")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(nested, "file.txt"), "review")
	var writes []string
	if err := w.Finish(next, true, func(path, content string) error {
		writes = append(writes, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(content), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(real, "new", "file.txt")
	if len(writes) != 1 || writes[0] != added {
		t.Fatalf("Review writes = %v; want [%s]", writes, added)
	}
	write(added, "editor updated")
	third, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(nested, "file.txt"), "editor updated")
	if err := w.Finish(third, true, neverWrite); err != nil {
		t.Fatal(err)
	}
}

func TestFinishRemovesDirectorySymlinkWithoutFollowingIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE passthrough of external links")
	}
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("concurrent_replacement=%t", replace), func(t *testing.T) {
			real := t.TempDir()
			outside := t.TempDir()
			target := filepath.Join(outside, "keep.txt")
			if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(real, "skills"), 0700); err != nil {
				t.Fatal(err)
			}
			rel := filepath.Join("skills", "tv")
			link := filepath.Join(real, rel)
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			w := openWorkspace(t, real)
			turn, err := w.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(w.Mount, "skills")); err != nil {
				t.Fatal(err)
			}
			if replace {
				newLink := filepath.Join(real, "replacement")
				if err := os.Symlink(outside, newLink); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(newLink, link); err != nil {
					t.Fatal(err)
				}
			}
			err = w.Finish(turn, true, func(path, _ string) error {
				t.Fatalf("unexpected text writeback for %s", path)
				return nil
			})
			if replace {
				if err == nil || !strings.Contains(err.Error(), "workspace changed during the prompt") {
					t.Fatalf("expected conflict for replacement symlink, got %v", err)
				}
				if got, err := os.Readlink(link); err != nil || got != outside {
					t.Fatalf("replacement symlink = %q, %v", got, err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("expected symlink removed, got %v", err)
				}
			}
			if contents, err := os.ReadFile(target); err != nil || string(contents) != "keep" {
				t.Fatalf("symlink target changed: %q, %v", contents, err)
			}
		})
	}
}

func TestFinishAcceptsAlreadyAppliedDeletion(t *testing.T) {
	for _, change := range []string{"file removed", "parent removed", "parent replaced with symlink"} {
		t.Run(change, func(t *testing.T) {
			real := t.TempDir()
			dir := filepath.Join(real, "skills")
			rel := filepath.Join("skills", "tv")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(real, rel), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			w := openWorkspace(t, real)
			turn, err := w.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(w.Mount, rel)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(real, rel)); err != nil {
				t.Fatal(err)
			}
			if change != "file removed" {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
			if change == "parent replaced with symlink" {
				outside := t.TempDir()
				target := filepath.Join(outside, "tv")
				if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, dir); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
						t.Fatalf("external target changed: %q, %v", data, err)
					}
				}()
			}
			err = w.Finish(turn, true, func(path, _ string) error {
				t.Fatalf("unexpected text writeback for %s", path)
				return nil
			})
			if change == "parent replaced with symlink" {
				if err == nil {
					t.Fatal("expected the replacement symlink to be rejected")
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFinishSynchronizesOversizedTextWithoutReview(t *testing.T) {
	real := t.TempDir()
	w := openWorkspace(t, real)

	turn1, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("tool", "codekb", "out", "knowledge.jsonl")
	mountFile := filepath.Join(w.Mount, rel)
	if err := os.MkdirAll(filepath.Dir(mountFile), 0755); err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte(`{"k":"v"}`+"\n"), review.MaxTextSize/10+100)
	if len(large) <= review.MaxTextSize {
		t.Fatalf("expected oversized test payload > %d, got %d", review.MaxTextSize, len(large))
	}
	if err := os.WriteFile(mountFile, large, 0644); err != nil {
		t.Fatal(err)
	}
	if err := w.Finish(turn1, true, func(path, _ string) error {
		t.Fatalf("unexpected Zed review writeback for oversized file %s", path)
		return nil
	}); err != nil {
		t.Fatalf("Finish failed for oversized text: %v", err)
	}
	realFile := filepath.Join(real, rel)
	if got, err := os.ReadFile(realFile); err != nil || !bytes.Equal(got, large) {
		t.Fatalf("real oversized writeback mismatch: len=%d err=%v", len(got), err)
	}

	// Turn 2: concurrent modification on an oversized text file keeps the overlay copy and reports conflict.
	turn2, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mountFile, append(bytes.Clone(large), []byte("agent\n")...), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realFile, append(bytes.Clone(large), []byte("external\n")...), 0644); err != nil {
		t.Fatal(err)
	}
	err = w.Finish(turn2, true, func(path, _ string) error {
		t.Fatalf("unexpected writeback on conflict: %s", path)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "workspace changed during the prompt; overlay copy kept") {
		t.Fatalf("expected concurrent change error on oversized text, got %v", err)
	}
	if got, err := os.ReadFile(realFile); err != nil || !bytes.HasSuffix(got, []byte("external\n")) {
		t.Fatalf("real oversized file overwritten on conflict: err=%v", err)
	}
}

func execInDir(dir, name string, args ...string) *exec.Cmd {
	// Enter dir after execve so pre-exec chdir inside Go's fork never triggers FUSE
	// lookups while the test process's FUSE goroutines are paused under -race.
	shArgs := append([]string{"-c", `cd -- "$1" && shift && exec "$@"`, "sh", dir, name}, args...)
	cmd := exec.Command("/bin/sh", shArgs...)
	cmd.Dir = os.TempDir()
	return cmd
}

func TestWorkspaceCloseUnblocksWhenDetachedProcessHoldsMount(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE mount")
	}
	real := t.TempDir()
	key := "detached-holder-" + filepath.Base(real)
	w, err := review.OpenKeyed(context.Background(), real, key)
	if err != nil {
		t.Skipf("review workspace unavailable: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = w.Close()
		}
	}()

	cmd := execInDir(w.Mount, "sh", "-c", "sleep 30 </dev/null >/dev/null 2>&1 & echo $!")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("spawn detached sleep in mount: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("parse detached pid %q: %v", out, err)
	}
	t.Cleanup(func() {
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
	})

	done := make(chan error, 1)
	go func() {
		done <- w.Close()
	}()
	select {
	case err := <-done:
		closed = true
		if err != nil {
			t.Fatalf("Close with detached mount holder failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close deadlocked while detached process held FUSE mount")
	}

	reopened, err := review.OpenKeyed(context.Background(), real, key)
	if err != nil {
		t.Fatalf("reopen same key after Close failed: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened workspace: %v", err)
	}
}

func TestFinishIgnoresMountGitStatusStatCacheOnExternalIndexOrHeadChange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	for _, tc := range []struct {
		name           string
		externalChange func(t *testing.T, realRepo string)
		agentStage     bool
		wantErr        string
		wantRealStatus string
	}{
		{
			name: "external staged change after mount git status",
			externalChange: func(t *testing.T, realRepo string) {
				if err := os.WriteFile(filepath.Join(realRepo, "go.mod"), []byte("module example.com/v2\n"), 0600); err != nil {
					t.Fatal(err)
				}
				runGit(realRepo, "add", "go.mod")
			},
			wantRealStatus: "M  go.mod",
		},
		{
			name: "external commit after mount git status",
			externalChange: func(t *testing.T, realRepo string) {
				if err := os.WriteFile(filepath.Join(realRepo, "go.mod"), []byte("module example.com/v2\n"), 0600); err != nil {
					t.Fatal(err)
				}
				runGit(realRepo, "add", "go.mod")
				runGit(realRepo, "commit", "-m", "bump module")
			},
			wantRealStatus: "",
		},
		{
			name: "real staging in mount still conflicts with external staging",
			externalChange: func(t *testing.T, realRepo string) {
				if err := os.WriteFile(filepath.Join(realRepo, "external.txt"), []byte("real"), 0600); err != nil {
					t.Fatal(err)
				}
				runGit(realRepo, "add", "external.txt")
			},
			agentStage: true,
			wantErr:    "staged entries changed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			nested := filepath.Join(root, "tv60http-a")
			if err := os.Mkdir(nested, 0700); err != nil {
				t.Fatal(err)
			}
			runGit(nested, "init", "-b", "main")
			if err := os.WriteFile(filepath.Join(nested, "go.mod"), []byte("module example.com/v1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			runGit(nested, "add", "go.mod")
			runGit(nested, "commit", "-m", "init")

			w := openWorkspace(t, root)
			mounted := filepath.Join(w.Mount, "tv60http-a")
			turn, err := w.Begin()
			if err != nil {
				t.Fatal(err)
			}

			// Read-only git status inside FUSE rewrites .git/index stat cache in upper because st_dev/st_ino differ.
			_ = runGit(mounted, "status")
			if tc.agentStage {
				if err := os.WriteFile(filepath.Join(mounted, "agent.txt"), []byte("agent"), 0600); err != nil {
					t.Fatal(err)
				}
				runGit(mounted, "add", "agent.txt")
			}

			tc.externalChange(t, nested)

			err = w.Finish(turn, true, func(path, _ string) error { return nil })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Finish error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Finish failed unexpectedly: %v", err)
			}
			if got := runGit(nested, "status", "--short"); got != tc.wantRealStatus {
				t.Fatalf("real git status = %q, want %q", got, tc.wantRealStatus)
			}
			if got := runGit(mounted, "status", "--short"); got != tc.wantRealStatus {
				t.Fatalf("mounted git status after Finish = %q, want %q", got, tc.wantRealStatus)
			}
		})
	}
}

func TestFinishWritesCommittedFilesDirectlyWithoutReviewCallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux FUSE semantics")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	t.Run("committed files sync directly while uncommitted file stays in review", func(t *testing.T) {
		root := t.TempDir()
		nested := filepath.Join(root, "tv60http-a")
		callbackRel := filepath.Join("internal", "component", "rewardedvip", "callback.go")
		if err := os.MkdirAll(filepath.Dir(filepath.Join(nested, callbackRel)), 0755); err != nil {
			t.Fatal(err)
		}
		runGit(nested, "init", "-b", "main")
		if err := os.WriteFile(filepath.Join(nested, callbackRel), []byte("package rewardedvip\nvar _ = \"\"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(nested, "add", callbackRel)
		runGit(nested, "commit", "-m", "init")
		// Leave a broken dirty edit in real disk before the commit turn starts.
		if err := os.WriteFile(filepath.Join(nested, callbackRel), []byte("package rewardedvip\nvar _ = req.Versionreq.Version\n"), 0644); err != nil {
			t.Fatal(err)
		}

		w := openWorkspace(t, root)
		mounted := filepath.Join(w.Mount, "tv60http-a")
		turn, err := w.Begin()
		if err != nil {
			t.Fatal(err)
		}
		fixed := "package rewardedvip\nvar _ = req.Version\n"
		if err := os.WriteFile(filepath.Join(mounted, callbackRel), []byte(fixed), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mounted, "new.go"), []byte("package main\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(mounted, "add", callbackRel, "new.go")
		runGit(mounted, "commit", "-m", "fix version")
		if err := os.WriteFile(filepath.Join(mounted, "notes.md"), []byte("uncommitted\n"), 0644); err != nil {
			t.Fatal(err)
		}

		var reviewWrites []string
		err = w.Finish(turn, true, func(path, content string) error {
			reviewWrites = append(reviewWrites, path)
			return os.WriteFile(path, []byte(content), 0644)
		})
		if err != nil {
			t.Fatalf("Finish failed: %v", err)
		}
		wantReview := filepath.Join(nested, "notes.md")
		if len(reviewWrites) != 1 || reviewWrites[0] != wantReview {
			t.Fatalf("review writes = %v, want only [%s]", reviewWrites, wantReview)
		}
		if got, err := os.ReadFile(filepath.Join(nested, callbackRel)); err != nil || string(got) != fixed {
			t.Fatalf("real callback.go = %q, err=%v", got, err)
		}
		if got, err := os.ReadFile(filepath.Join(nested, "new.go")); err != nil || string(got) != "package main\n" {
			t.Fatalf("real new.go = %q, err=%v", got, err)
		}
		if status := runGit(nested, "status", "--porcelain"); status != "?? notes.md" {
			t.Fatalf("real git status = %q, want %q", status, "?? notes.md")
		}
	})

	t.Run("post-commit edit still goes to review", func(t *testing.T) {
		root := t.TempDir()
		runGit(root, "init", "-b", "main")
		if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("v1\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(root, "add", "app.go")
		runGit(root, "commit", "-m", "init")

		w := openWorkspace(t, root)
		turn, err := w.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Mount, "app.go"), []byte("v2\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(w.Mount, "add", "app.go")
		runGit(w.Mount, "commit", "-m", "v2")
		if err := os.WriteFile(filepath.Join(w.Mount, "app.go"), []byte("v3\n"), 0644); err != nil {
			t.Fatal(err)
		}

		var reviewWrites []string
		err = w.Finish(turn, true, func(path, content string) error {
			reviewWrites = append(reviewWrites, path)
			return os.WriteFile(path, []byte(content), 0644)
		})
		if err != nil {
			t.Fatalf("Finish failed: %v", err)
		}
		if len(reviewWrites) != 1 || reviewWrites[0] != filepath.Join(root, "app.go") {
			t.Fatalf("review writes = %v, want app.go", reviewWrites)
		}
	})

	t.Run("review callback error leaves committed file and real git untouched", func(t *testing.T) {
		root := t.TempDir()
		runGit(root, "init", "-b", "main")
		if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("v1\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(root, "add", "app.go")
		runGit(root, "commit", "-m", "init")
		initHead := runGit(root, "rev-parse", "HEAD")

		w := openWorkspace(t, root)
		turn, err := w.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Mount, "app.go"), []byte("v2\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runGit(w.Mount, "add", "app.go")
		runGit(w.Mount, "commit", "-m", "v2")
		if err := os.WriteFile(filepath.Join(w.Mount, "notes.md"), []byte("pending\n"), 0644); err != nil {
			t.Fatal(err)
		}

		err = w.Finish(turn, true, func(path, content string) error {
			return errors.New("client rejected write")
		})
		if err == nil || !strings.Contains(err.Error(), "client rejected write") {
			t.Fatalf("Finish error = %v, want client rejected write", err)
		}
		if got, err := os.ReadFile(filepath.Join(root, "app.go")); err != nil || string(got) != "v1\n" {
			t.Fatalf("real app.go = %q, err=%v, want v1", got, err)
		}
		if got := runGit(root, "rev-parse", "HEAD"); got != initHead {
			t.Fatalf("real HEAD = %s, want %s", got, initHead)
		}
	})
}
