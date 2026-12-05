package review

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"unicode/utf8"
)

type Turn struct {
	upper, real map[string]fs.FileInfo
	git         map[string]gitTurn
}

func snapshot(root string, upper bool) (map[string]fs.FileInfo, error) {
	files := make(map[string]fs.FileInfo)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if excluded(rel) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if upper && entry.IsDir() {
			return nil
		}
		files[rel], err = entry.Info()
		return err
	})
	return files, err
}

func same(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
}

// Begin captures baseline snapshots of the real workspace, upper dir, and both .git trees before a turn starts.
// At turn end these snapshots determine which files the agent changed and whether the real workspace changed concurrently.
func (w *Workspace) Begin() (*Turn, error) {
	for rel := range w.refresh {
		if err := w.refreshFile(rel); err != nil {
			return nil, fmt.Errorf("refresh %s: %w", rel, err)
		}
	}
	// Pass w.source (the symlink-resolved real path) explicitly:
	// WalkDir does not follow a symlink passed as its root argument.
	real, err := snapshot(w.source, false)
	if err != nil {
		return nil, err
	}
	upper, err := snapshot(w.upper, true)
	if err != nil {
		return nil, err
	}
	git, err := w.beginGit(real, upper)
	if err != nil {
		return nil, err
	}
	return &Turn{real: real, upper: upper, git: git}, nil
}

func (w *Workspace) refreshFile(rel string) error {
	path := filepath.Join(w.Mount, rel)
	real, err := regular(w.source, rel)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := regular(w.Mount, rel); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return os.Remove(path)
	}
	if err != nil {
		return err
	}
	actual, err := readFile(filepath.Join(w.source, rel))
	if err != nil {
		return err
	}
	mounted, err := regular(w.Mount, rel)
	if err == nil {
		old, err := readFile(path)
		if err != nil {
			return err
		}
		if bytes.Equal(actual, old) && mounted.Mode().Perm() == real.Mode().Perm() {
			return nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(path, actual, real.Mode().Perm()); err != nil {
		return err
	}
	return os.Chmod(path, real.Mode().Perm())
}

// replayMu serializes disk baseline checks and writebacks across Review sessions
// so two sessions writing back to the same real workspace never mistake each other's changes for conflicts.
var replayMu sync.Mutex

// Finish collects changes after a turn ends.
// When apply is false it checks for conflicts without writing back;
// plain text changes are written back via the write callback (ultimately the client's fs/write_text_file),
// including empty contents for deleted text files.
func (w *Workspace) Finish(t *Turn, apply bool, write func(string, string) error) error {
	upper, err := snapshot(w.upper, true)
	if err != nil {
		return err
	}
	var changes []string
	for rel, info := range upper {
		if !same(t.upper[rel], info) {
			changes = append(changes, rel)
		}
	}
	slices.Sort(changes)
	replayMu.Lock()
	defer replayMu.Unlock()
	deletions, writes, err := w.splitChanges(t, upper, changes)
	if err != nil {
		return err
	}
	if apply {
		if err := w.finishGit(t, false); err != nil {
			return err
		}
	}
	var checkout map[string]bool
	if apply {
		checkout, err = w.checkoutPaths(t, deletions, writes)
		if err != nil {
			return err
		}
	}
	var failures []error
	for _, rel := range writes {
		if err := w.replay(t, rel, apply, checkout[rel], write); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", rel, err))
		}
	}
	if len(failures) != 0 {
		return errors.Join(failures...)
	}
	if apply {
		// Write destinations first, so a failed addition cannot clear its source.
		if len(deletions) != 0 {
			root, err := os.OpenRoot(w.source)
			if err != nil {
				return err
			}
			defer root.Close()
			for _, rel := range deletions {
				var err error
				if checkout[rel] {
					err = w.writeUnreviewed(t, rel, nil, 0, true)
				} else {
					err = w.clearDeletedText(root, t, rel, write)
				}
				if err != nil {
					failures = append(failures, fmt.Errorf("%s: %w", rel, err))
				}
			}
			if len(failures) != 0 {
				return errors.Join(failures...)
			}
		}
		return w.finishGit(t, true)
	}
	return nil
}

func (w *Workspace) clearDeletedText(root *os.Root, t *Turn, rel string, write func(string, string) error) error {
	if _, err := os.Lstat(filepath.Join(w.Mount, rel)); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("overlay deletion is inconsistent with the mounted workspace")
	}
	data, current, err := reviewFile(root, w.source, rel)
	if err != nil {
		return err
	}
	if !same(t.real[rel], current) {
		return errors.New("workspace file changed during the prompt; overlay copy kept")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return w.writeUnreviewed(t, rel, nil, 0, false)
	}
	if len(data) != 0 {
		if err := write(filepath.Join(w.Real, rel), ""); err != nil {
			return err
		}
	}
	w.refresh[rel] = true
	return nil
}

func (w *Workspace) replay(t *Turn, rel string, apply, checkout bool, write func(string, string) error) error {
	info, err := regular(w.Mount, rel)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(w.Mount)
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !same(info, opened) {
		return errors.New("overlay file changed during writeback")
	}
	if checkout {
		return w.writeUnreviewed(t, rel, file, info.Mode(), true)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxTextSize+1))
	if err != nil {
		return err
	}
	text := data
	if len(data) > MaxTextSize && int64(len(data)) < info.Size() {
		// The read cap may split a multi-byte UTF-8 rune at the end;
		// back up to the start of the last complete rune to avoid decoding invalid bytes.
		end := len(text) - 1
		for end > 0 && !utf8.RuneStart(text[end]) && len(text)-end < utf8.UTFMax {
			end--
		}
		if !utf8.FullRune(text[end:]) {
			text = text[:end]
		}
	}
	if !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0 {
		if !apply {
			return nil
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return w.writeUnreviewed(t, rel, file, info.Mode(), false)
	}
	if len(data) > MaxTextSize {
		return fmt.Errorf("file exceeds %d bytes", MaxTextSize)
	}
	path := filepath.Join(w.Real, rel)
	current, err := regular(w.source, rel)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Existing files are replayed as text only. Keep the real file's mode.
	if current == nil && info.Mode().Perm()&0111 != 0 {
		return errors.New("permission changes stay in the isolated workspace")
	}
	if current != nil {
		original, err := readFile(filepath.Join(w.source, rel))
		if err != nil {
			return err
		}
		if bytes.Equal(original, data) {
			w.refresh[rel] = true
			return nil
		}
	}
	if !same(t.real[rel], current) {
		if !apply {
			return nil
		}
		// The baseline changed externally, so conflicting edits cannot be sent via fs/write_text_file;
		// export a patch against the current workspace contents for manual review instead.
		baseline := &Turn{real: map[string]fs.FileInfo{rel: current}}
		patch, err := w.exportPatch(baseline, nil, []string{rel})
		if err != nil {
			return fmt.Errorf("workspace file changed during the prompt; overlay copy kept; could not export conflict patch: %w", err)
		}
		return fmt.Errorf("workspace file changed during the prompt; review the conflict patch at %s before applying it", patch)
	}
	if apply {
		if err := write(path, string(data)); err != nil {
			return err
		}
	}
	w.refresh[rel] = true
	return nil
}
