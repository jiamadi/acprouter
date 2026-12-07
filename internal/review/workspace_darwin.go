package review

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func openPlatformWorkspace(ctx context.Context, cwd, real, key string) (*Workspace, error) {
	if err := Check(); err != nil {
		return nil, err
	}
	var volume unix.Statfs_t
	if err := unix.Statfs(real, &volume); err != nil {
		return nil, err
	}
	if unix.ByteSliceToString(volume.Fstypename[:]) != "apfs" {
		return nil, errors.New("macOS Review requires an APFS workspace")
	}
	// clonefile requires the clone and the source to be on the same volume.
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil, err
	}
	source, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	temp, err := os.Stat(base)
	if _, inside := Relative(real, base); inside || err != nil || !sameDevice(source, temp) {
		base = filepath.Dir(real)
		parent, err := os.Stat(base)
		if base == real || err != nil || !sameDevice(source, parent) {
			return nil, errors.New("macOS Review needs a temporary directory outside the project on the same APFS volume")
		}
	}
	dir, lock, err := prepareWorkspaceDir(base, key, func(dir string) error {
		_, sourceInside := Relative(dir, real)
		_, cloneInside := Relative(real, dir)
		if sourceInside || cloneInside {
			return errors.New("workspace and clone paths must be non-overlapping")
		}
		return os.RemoveAll(dir)
	})
	if err != nil {
		return nil, err
	}
	var watcher cloneWatcher
	cleanup := func() error {
		if watcher != nil {
			watcher.Close()
		}
		if lock != nil {
			defer lock.Close()
		}
		return os.RemoveAll(dir)
	}
	ready := false
	defer func() {
		if !ready {
			_ = cleanup()
		}
	}()
	mount := filepath.Join(dir, "view", filepath.Base(real))
	if err := os.MkdirAll(mount, 0700); err != nil {
		return nil, err
	}
	watcher, err = watchCloneSource(real)
	if err != nil {
		return nil, err
	}
	clone := &clonedWorkspace{
		watcher: watcher, entries: make(map[string]cloneEntry),
		copyFile: cloneAPFSFile, same: sameCloneEntry,
	}
	w := &Workspace{Real: cwd, Mount: mount, source: real, upper: mount, clone: clone, close: cleanup, refresh: make(map[string]bool)}
	if err := clone.initialize(ctx, w); err != nil {
		return nil, err
	}
	ready = true
	return w, nil
}

func sameCloneEntry(a, b fs.FileInfo) bool {
	if a != nil && b != nil && a.IsDir() && b.IsDir() {
		return os.SameFile(a, b) && a.Mode() == b.Mode()
	}
	if !same(a, b) || a == nil {
		return a == nil && b == nil
	}
	return a.Sys().(*syscall.Stat_t).Ctimespec == b.Sys().(*syscall.Stat_t).Ctimespec
}

func cloneAPFSFile(source, dest *os.Root, rel string, info fs.FileInfo) error {
	// Pass an open regular file and a scoped directory descriptor to clonefile.
	in, err := source.OpenFile(rel, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	actual, err := in.Stat()
	if err != nil || !sameCloneEntry(info, actual) {
		return errors.New("source file changed during clone")
	}
	parent, err := dest.Open(filepath.Dir(rel))
	if err != nil {
		return err
	}
	defer parent.Close()
	temp := cloneTempName()
	name := filepath.Base(rel)
	if err := unix.Fclonefileat(int(in.Fd()), int(parent.Fd()), temp, unix.CLONE_NOOWNERCOPY); err != nil {
		return fmt.Errorf("APFS clonefile: %w", err)
	}
	defer unix.Unlinkat(int(parent.Fd()), temp, 0)
	actual, err = in.Stat()
	if err != nil || !sameCloneEntry(info, actual) {
		return errors.New("source file changed during clone")
	}
	return unix.Renameat(int(parent.Fd()), temp, int(parent.Fd()), name)
}
