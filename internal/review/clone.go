package review

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type cloneWatcher interface {
	Changes() map[string]bool
	Close()
}

type cloneEntry struct {
	source, view fs.FileInfo
}

type clonedWorkspace struct {
	watcher  cloneWatcher
	entries  map[string]cloneEntry
	copyFile func(source, dest *os.Root, rel string, info fs.FileInfo) error
	same     func(a, b fs.FileInfo) bool
}

func cloneTempName() string { return ".acprouter-clone-" + rand.Text() }

func (c *clonedWorkspace) initialize(ctx context.Context, w *Workspace) error {
	source, err := os.OpenRoot(w.source)
	if err != nil {
		return err
	}
	defer source.Close()
	view, err := os.OpenRoot(w.Mount)
	if err != nil {
		return err
	}
	defer view.Close()
	return fs.WalkDir(source.FS(), ".", func(rel string, dirEntry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := dirEntry.Info()
		if err != nil {
			return err
		}
		if err := c.install(source, view, rel, info); err != nil {
			return fmt.Errorf("clone %s: %w", rel, err)
		}
		return nil
	})
}

// reconcile updates only entries whose private copies still match the last
// synchronized version, or whose edits were successfully replayed. No files
// are replaced while an agent turn is executing.
func (c *clonedWorkspace) reconcile(w *Workspace, real, view map[string]fs.FileInfo) ([]string, error) {
	events := c.watcher.Changes()
	sourceRoot, err := os.OpenRoot(w.source)
	if err != nil {
		return nil, err
	}
	defer sourceRoot.Close()
	viewRoot, err := os.OpenRoot(w.Mount)
	if err != nil {
		return nil, err
	}
	defer viewRoot.Close()

	paths := make([]string, 0, len(real)+len(c.entries))
	for rel := range real {
		if rel != "." {
			paths = append(paths, rel)
		}
	}
	for rel := range c.entries {
		if real[rel] == nil {
			paths = append(paths, rel)
		}
	}
	slices.Sort(paths)
	refreshedParents := make(map[string]bool)
	for rel := range w.refresh {
		for parent := filepath.Dir(rel); parent != "." && !refreshedParents[parent]; parent = filepath.Dir(parent) {
			refreshedParents[parent] = true
		}
	}
	clean := map[string]bool{".": true}
	for _, rel := range paths {
		old := c.entries[rel]
		current, next := view[rel], real[rel]
		sharedDirectory := next != nil && next.IsDir() &&
			((current != nil && current.IsDir()) || (current == nil && refreshedParents[rel]))
		clean[rel] = clean[filepath.Dir(rel)] && (sharedDirectory || c.same(old.view, current))
	}

	// Remove old entries bottom-up so a clean directory can be removed or
	// replaced without ever removing an agent-created child.
	for i := len(paths) - 1; i >= 0; i-- {
		rel := paths[i]
		current, next := view[rel], real[rel]
		if !clean[rel] || current == nil || (next != nil && current.IsDir() == next.IsDir()) {
			continue
		}
		if err := viewRoot.Remove(rel); err != nil {
			if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
				clean[rel] = false
				continue
			}
			return nil, err
		}
		delete(view, rel)
		entry := c.entries[rel]
		entry.view = nil
		c.entries[rel] = entry
	}

	var draftConflicts []string
	for _, rel := range paths {
		old, next := c.entries[rel], real[rel]
		if !clean[rel] {
			// A draft must retain the real-file baseline it was edited against.
			// A later prompt editing the draft can then detect a conflict.
			if !c.same(old.source, next) {
				draftConflicts = append(draftConflicts, rel)
			}
			if old.source == nil {
				delete(real, rel)
			} else if !old.source.IsDir() && (next == nil || !next.IsDir()) {
				real[rel] = old.source
			}
			continue
		}
		if next == nil {
			delete(c.entries, rel)
			delete(w.refresh, rel)
			continue
		}
		current := view[rel]
		if !w.refresh[rel] && !events[rel] && c.same(old.source, next) && c.same(old.view, current) {
			continue
		}
		parent := filepath.Dir(rel)
		if parent != "." && (view[parent] == nil || !view[parent].IsDir()) {
			continue
		}
		actual, err := viewRoot.Lstat(rel)
		if err != nil && !isMissingPathErr(err) {
			return nil, err
		}
		if !c.same(current, actual) {
			// On a case-insensitive volume this can be an existing draft
			// whose name differs from the source only in capitalization.
			delete(real, rel)
			draftConflicts = append(draftConflicts, rel)
			continue
		}
		if current != nil && current.IsDir() {
			if err := viewRoot.Chmod(rel, cloneDirMode(next)); err != nil {
				return nil, err
			}
			if err := c.record(viewRoot, rel, next); err != nil {
				return nil, err
			}
		} else if err := c.install(sourceRoot, viewRoot, rel, next); err != nil {
			return nil, fmt.Errorf("refresh clone %s: %w", rel, err)
		}
		if actual := c.entries[rel].view; actual != nil {
			view[rel] = actual
		} else {
			delete(view, rel)
		}
		delete(w.refresh, rel)
	}
	return draftConflicts, nil
}

func cloneDirMode(info fs.FileInfo) fs.FileMode {
	// The clone owner must be able to update and clean up the private tree.
	return info.Mode().Perm() | 0700
}

func (c *clonedWorkspace) install(source, view *os.Root, rel string, info fs.FileInfo) error {
	switch {
	case info.IsDir():
		if err := view.Mkdir(rel, cloneDirMode(info)); err != nil {
			return err
		}
	case filepath.Base(rel) == ".git" || gitClonePointer(rel):
		// Git worktree pointers and object alternates can refer outside the clone.
	case info.Mode().IsRegular():
		if err := c.copyFile(source, view, rel, info); err != nil {
			return err
		}
	case info.Mode()&fs.ModeSymlink != 0:
		if err := c.installLink(source, view, rel); err != nil {
			return err
		}
	default:
		if err := view.Remove(rel); err != nil && !isMissingPathErr(err) {
			return err
		}
	}
	if excluded(rel) {
		return nil
	}
	return c.record(view, rel, info)
}

func gitClonePointer(rel string) bool {
	path := "/" + filepath.ToSlash(rel)
	return strings.HasSuffix(path, "/.git/commondir") ||
		strings.HasSuffix(path, "/.git/objects/info/alternates")
}

func (c *clonedWorkspace) record(view *os.Root, rel string, info fs.FileInfo) error {
	cloned, err := view.Lstat(rel)
	if err != nil && !isMissingPathErr(err) {
		return err
	}
	c.entries[rel] = cloneEntry{source: info, view: cloned}
	return nil
}

func (c *clonedWorkspace) installLink(source, dest *os.Root, rel string) error {
	target, err := filepath.EvalSymlinks(filepath.Join(source.Name(), rel))
	if err != nil && !isMissingPathErr(err) && !errors.Is(err, syscall.ELOOP) {
		return err
	}
	target, inside := Relative(source.Name(), target)
	if err != nil || !inside {
		if err := dest.Remove(rel); err != nil && !isMissingPathErr(err) {
			return err
		}
		return nil
	}
	link, err := filepath.Rel(filepath.Dir(rel), target)
	if err != nil {
		return err
	}
	temp := filepath.Join(filepath.Dir(rel), cloneTempName())
	if err := dest.Symlink(link, temp); err != nil {
		return err
	}
	defer dest.Remove(temp)
	return dest.Rename(temp, rel)
}
