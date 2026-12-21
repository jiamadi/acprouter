package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Check verifies the environment prerequisites before enabling Review mode:
// Linux is required, fusermount3 must be in PATH, and /dev/fuse must be accessible.
// Checked at daemon startup and again on every connection that enables Review.
func Check() error {
	if _, err := exec.LookPath("fusermount3"); err != nil {
		return fmt.Errorf("acprouter requires fusermount3 in PATH: %w", err)
	}
	device, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open /dev/fuse: %w", err)
	}
	return device.Close()
}

func openPlatformWorkspace(_ context.Context, cwd, real, key string) (*Workspace, error) {
	unmount, err := exec.LookPath("fusermount3")
	if err != nil {
		return nil, err
	}
	dir, lockFile, err := prepareWorkspaceDir(os.TempDir(), key, func(dir string) error { return cleanStaleMountDir(dir, unmount) })
	if err != nil {
		return nil, err
	}
	w := &Workspace{
		Real: cwd, source: real, upper: filepath.Join(dir, "upper"),
		Mount: filepath.Join(dir, "view", filepath.Base(real)), refresh: make(map[string]bool),
	}
	w.close = func() error {
		if lockFile != nil {
			defer lockFile.Close()
		}
		return os.RemoveAll(dir)
	}
	ready := false
	defer func() {
		if !ready {
			if err := w.Close(); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
	}()
	if _, ok := Relative(real, dir); ok {
		return nil, errors.New("workspace and overlay paths must be non-overlapping")
	}
	for _, path := range []string{w.upper, w.Mount} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
	}
	server, err := mountCOW(w.Mount, real, w.upper)
	if err != nil {
		return nil, err
	}
	var connID uint32
	hasConnID := false
	var mntSt syscall.Stat_t
	if err := syscall.Stat(w.Mount, &mntSt); err == nil {
		connID = unix.Minor(uint64(mntSt.Dev))
		hasConnID = true
	}
	w.close = func() error {
		if lockFile != nil {
			defer lockFile.Close()
		}
		if err := server.Unmount(); err != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = exec.CommandContext(ctx, unmount, "-uz", w.Mount).Run()
			cancel()
		}
		waitDone := make(chan struct{})
		go func() {
			server.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(200 * time.Millisecond):
			// A detached child (e.g. background language/worker server) can still pin
			// the kernel FUSE connection after MNT_DETACH; abort it so /dev/fuse unblocks.
			if hasConnID {
				_ = os.WriteFile(fmt.Sprintf("/sys/fs/fuse/connections/%d/abort", connID), []byte("1"), 0)
			}
			select {
			case <-waitDone:
			case <-time.After(2 * time.Second):
			}
		}
		parent, err := os.Stat(filepath.Dir(w.Mount))
		current, statErr := os.Stat(w.Mount)
		if err != nil || statErr != nil || !sameDevice(parent, current) {
			return fmt.Errorf("could not unmount %s; overlay kept at %s", w.Mount, dir)
		}
		return os.RemoveAll(dir)
	}
	ready = true
	return w, nil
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
