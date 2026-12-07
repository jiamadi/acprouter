package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type Workspace struct {
	Real, Mount string
	dir, upper  string
	source      string
	unmount     string
	lock        *os.File
	process     *exec.Cmd
	done        chan struct{}
	reapErr     error

	// refresh tracks files that must be synced back into the mount from a previous turn.
	// lastReal records the previous turn's real-workspace snapshot to detect external edits.
	// Accessed only on the turn-handling path, so no lock is needed.
	refresh  map[string]bool
	lastReal map[string]fs.FileInfo
}

// Check verifies the environment prerequisites before enabling Review mode:
// Linux is required, fuse-overlayfs and fusermount3 must be in PATH, and /dev/fuse must be accessible.
// Checked at daemon startup and again on every connection that enables Review.
func Check() error {
	if runtime.GOOS != "linux" {
		return errors.New("acprouter review workspaces require Linux")
	}
	for _, name := range []string{"fuse-overlayfs", "fusermount3"} {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("acprouter requires %s in PATH", name)
		}
	}
	device, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open /dev/fuse: %w", err)
	}
	return device.Close()
}

// Open creates a one-off overlay mount for the given workspace.
// The real directory acts as lowerdir, while upper/work live in a temporary directory so agent writes stay in upper.
func Open(ctx context.Context, cwd string) (*Workspace, error) {
	return openWorkspace(ctx, cwd, "")
}

// OpenKeyed creates an isolated workspace at a deterministic path derived from key.
// If no active workspace holds that key, it reuses the hashed directory;
// otherwise it falls back to a random temporary directory so two sessions never collide on the same mount point.
func OpenKeyed(ctx context.Context, cwd, key string) (*Workspace, error) {
	return openWorkspace(ctx, cwd, key)
}

func openWorkspace(ctx context.Context, cwd, key string) (*Workspace, error) {
	real, err := filepath.EvalSymlinks(filepath.Clean(cwd))
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace is not a directory: %s", cwd)
	}
	unmount, err := exec.LookPath("fusermount3")
	if err != nil {
		return nil, err
	}
	dir, lockFile, err := prepareMountDir(key, unmount)
	if err != nil {
		return nil, err
	}
	w := &Workspace{
		Real: filepath.Clean(cwd), source: real, dir: dir, upper: filepath.Join(dir, "upper"),
		Mount: filepath.Join(dir, "view", filepath.Base(real)), unmount: unmount, lock: lockFile, refresh: make(map[string]bool),
	}
	ready := false
	defer func() {
		if !ready {
			if err := w.Close(); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
	}()
	if _, ok := Relative(real, dir); ok || strings.ContainsAny(real+dir, ",:\\") {
		return nil, errors.New("workspace and overlay paths must be non-overlapping and contain no comma, colon or backslash")
	}
	work := filepath.Join(dir, "work")
	for _, path := range []string{w.upper, work, w.Mount} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
	}
	before, err := os.Stat(w.Mount)
	if err != nil {
		return nil, err
	}
	options := "lowerdir=" + real + ",upperdir=" + w.upper + ",workdir=" + work
	w.process = exec.Command("fuse-overlayfs", "-f", "-o", options, w.Mount)
	w.process.Stdout = os.Stderr
	w.process.Stderr = os.Stderr
	w.process.Env = append(os.Environ(), "FUSE_OVERLAYFS_DISABLE_OVL_WHITEOUT=1")
	if err := w.process.Start(); err != nil {
		w.process = nil
		return nil, err
	}
	w.done = make(chan struct{})
	go func() {
		w.reapErr = w.process.Wait()
		close(w.done)
	}()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-w.done:
			return nil, fmt.Errorf("fuse-overlayfs exited before mount: %v", w.reapErr)
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for fuse-overlayfs mount: %w", ctx.Err())
		case <-ticker.C:
			if now, err := os.Stat(w.Mount); err == nil && !os.SameFile(before, now) {
				lastReal, err := snapshot(w.source, false)
				if err != nil {
					return nil, err
				}
				w.lastReal = lastReal
				ready = true
				return w, nil
			}
		}
	}
}

func prepareMountDir(key, unmount string) (string, *os.File, error) {
	if key != "" {
		base := filepath.Join(os.TempDir(), fmt.Sprintf("acprouter-%d", os.Getuid()))
		if err := ensureUserDir(base); err == nil {
			sum := sha256.Sum256([]byte(key))
			id := hex.EncodeToString(sum[:8])
			lockFile, ok, lockErr := tryFlock(filepath.Join(base, id+".lock"))
			if lockErr == nil && ok {
				dir := filepath.Join(base, id)
				if err := cleanStaleMountDir(dir, unmount); err != nil {
					_ = lockFile.Close()
					return "", nil, err
				}
				return dir, lockFile, nil
			}
		}
	}
	dir, err := os.MkdirTemp("", "acprouter-")
	return dir, nil, err
}

func cleanStaleMountDir(dir, unmount string) error {
	viewDir := filepath.Join(dir, "view")
	if entries, err := os.ReadDir(viewDir); err == nil {
		for _, entry := range entries {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = exec.CommandContext(ctx, unmount, "-uz", filepath.Join(viewDir, entry.Name())).Run()
			cancel()
		}
	}
	return os.RemoveAll(dir)
}

func (w *Workspace) Close() error {
	if w.lock != nil {
		defer func() {
			_ = w.lock.Close()
			w.lock = nil
		}()
	}
	if w.process != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, w.unmount, "-uz", w.Mount).Run()
		_ = w.process.Process.Kill()
		<-w.done
		// Wait until the mount point returns to the parent filesystem before removing the overlay directory,
		// otherwise removing an active mount leaves behind an uncleaned mount point.
		parent, err := os.Stat(filepath.Dir(w.Mount))
		current, statErr := os.Stat(w.Mount)
		if err != nil || statErr != nil || !sameDevice(parent, current) {
			return fmt.Errorf("could not unmount %s; overlay kept at %s", w.Mount, w.dir)
		}
	}
	return os.RemoveAll(w.dir)
}

func Relative(root, path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func excluded(path string) bool {
	for _, name := range strings.Split(path, string(filepath.Separator)) {
		switch name {
		case ".git", "node_modules", ".venv":
			return true
		}
	}
	return false
}

// regular accepts only regular files and walks each parent component
// to reject symlinks or special files that could escape the mount boundary.
func regular(root, rel string) (fs.FileInfo, error) {
	path := root
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if i == len(parts)-1 && info.Mode().IsRegular() {
			return info, nil
		}
		if !info.IsDir() || i == len(parts)-1 {
			return nil, fmt.Errorf("not a regular file path: %s", rel)
		}
	}
	return nil, fs.ErrInvalid
}

const MaxTextSize = 8 << 20

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readTextBytes(f)
}

func readTextBytes(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, MaxTextSize+1))
	if len(data) > MaxTextSize {
		return nil, fmt.Errorf("file exceeds %d bytes", MaxTextSize)
	}
	return data, err
}
