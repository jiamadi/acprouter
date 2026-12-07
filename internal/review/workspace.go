package review

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Workspace struct {
	Real, Mount   string
	upper, source string
	close         func() error
	clone         *clonedWorkspace

	// refresh tracks files that must be reconciled in upper on the next turn after Finish.
	// Accessed only on the turn-handling path, so no lock is needed.
	refresh map[string]bool
}

// Open creates a one-off copy-on-write Review workspace.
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
	absolute, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(absolute)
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
	return openPlatformWorkspace(ctx, filepath.Clean(cwd), real, key)
}

func (w *Workspace) Close() error {
	if w.close != nil {
		closeWorkspace := w.close
		w.close = nil
		return closeWorkspace()
	}
	return nil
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
