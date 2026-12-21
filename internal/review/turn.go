package review

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

const opaqueMarker = ".wh..wh.opq"

type Turn struct {
	upper, real map[string]fs.FileInfo
	git         map[string]gitTurn
	baseText    map[string][]byte
	baseDirty   map[string]bool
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

func (w *Workspace) sameEntry(a, b fs.FileInfo) bool {
	if w.clone != nil {
		return w.clone.same(a, b)
	}
	return same(a, b)
}

// Begin captures baseline snapshots of the real workspace, upper dir, and both .git trees before a turn starts.
// At turn end these snapshots determine which files the agent changed and whether the real workspace changed concurrently.
func (w *Workspace) Begin() (*Turn, error) {
	if w.clone == nil {
		for rel := range w.refresh {
			if err := w.refreshFile(rel); err != nil {
				return nil, fmt.Errorf("refresh %s: %w", rel, err)
			}
		}
	}
	// Pass w.source (the symlink-resolved real path) explicitly:
	// WalkDir does not follow a symlink passed as its root argument.
	real, err := snapshot(w.source, false)
	if err != nil {
		return nil, err
	}
	var draftConflicts []string
	upper, err := snapshot(w.upper, w.clone == nil)
	if err != nil {
		return nil, err
	}
	if w.clone != nil {
		draftConflicts, err = w.clone.reconcile(w, real, upper)
		if err != nil {
			return nil, err
		}
	}
	git, baseText, baseDirty, err := w.beginGit(real)
	if err != nil {
		return nil, err
	}
	for _, rel := range draftConflicts {
		delete(baseText, rel)
		baseDirty[rel] = true
	}
	return &Turn{real: real, upper: upper, git: git, baseText: baseText, baseDirty: baseDirty}, nil
}

func (w *Workspace) refreshFile(rel string) error {
	up := filepath.Join(w.upper, rel)
	if info, err := os.Lstat(up); err == nil && !info.IsDir() {
		if err := os.Remove(up); err != nil && !isMissingPathErr(err) {
			return err
		}
	} else if err != nil && !isMissingPathErr(err) {
		return err
	}
	wh := filepath.Join(filepath.Dir(up), ".wh."+filepath.Base(up))
	if err := os.Remove(wh); err != nil && !isMissingPathErr(err) {
		return err
	}
	if _, err := os.Lstat(filepath.Join(w.source, rel)); err == nil {
		for dir := filepath.Dir(rel); dir != "." && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
			ancWh := filepath.Join(w.upper, filepath.Dir(dir), ".wh."+filepath.Base(dir))
			if err := os.Remove(ancWh); err != nil && !isMissingPathErr(err) {
				return err
			}
			ancOpq := filepath.Join(w.upper, dir, opaqueMarker)
			if err := os.Remove(ancOpq); err != nil && !isMissingPathErr(err) {
				return err
			}
		}
	}
	pruneEmptyUpperDirs(w.upper, filepath.Dir(rel))
	delete(w.refresh, rel)
	return nil
}

func pruneEmptyUpperDirs(root, relDir string) {
	for dir := relDir; dir != "." && dir != "" && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if err := os.Remove(filepath.Join(root, dir)); err != nil {
			return
		}
	}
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
		if (w.clone == nil || info.Mode().IsRegular()) && !w.sameEntry(t.upper[rel], info) {
			changes = append(changes, rel)
		}
	}
	slices.Sort(changes)
	replayMu.Lock()
	defer replayMu.Unlock()
	var deletions, writes []string
	if w.clone != nil {
		if apply {
			defer func() {
				for rel := range w.refresh {
					entry := w.clone.entries[rel]
					entry.view = upper[rel]
					w.clone.entries[rel] = entry
				}
			}()
		}
		writes = changes
		for rel, old := range t.upper {
			if upper[rel] == nil && removableEntry(old.Mode()) && t.real[rel] != nil {
				deletions = append(deletions, rel)
			}
		}
		slices.Sort(deletions)
	} else {
		deletions, writes, err = w.splitChanges(t, upper, changes)
		if err != nil {
			return err
		}
	}
	var committedHeads map[string]string
	if apply && w.clone == nil {
		if err := w.finishGit(t, false); err != nil {
			return err
		}
		committedHeads = w.committedOverlayHeads(t)
	}
	var failures []error
	var directWrites []directWrite
	for _, rel := range writes {
		dw, err := w.replay(t, rel, apply, committedHeads, write)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", rel, err))
			continue
		}
		if dw != nil {
			directWrites = append(directWrites, *dw)
		}
	}
	if len(failures) != 0 {
		return errors.Join(failures...)
	}
	if apply {
		for _, dw := range directWrites {
			if err := w.writeUnreviewed(t, dw.rel, bytes.NewReader(dw.data), dw.mode); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", dw.rel, err))
			} else {
				w.refresh[dw.rel] = true
			}
		}
		if len(failures) != 0 {
			return errors.Join(failures...)
		}
		// Write destinations first, so a failed addition cannot clear its source.
		if len(deletions) != 0 {
			for _, rel := range deletions {
				if err := w.deleteFile(t, rel); err != nil {
					failures = append(failures, fmt.Errorf("%s: %w", rel, err))
				}
			}
			if len(failures) != 0 {
				return errors.Join(failures...)
			}
		}
		if w.clone == nil {
			return w.finishGit(t, true)
		}
	}
	return nil
}

type directWrite struct {
	rel  string
	data []byte
	mode fs.FileMode
}

func (w *Workspace) deleteFile(t *Turn, rel string) error {
	if _, err := os.Lstat(filepath.Join(w.Mount, rel)); !isMissingPathErr(err) {
		return errors.New("overlay deletion is inconsistent with the mounted workspace")
	}
	if err := w.writeUnreviewed(t, rel, nil, 0); err != nil {
		return err
	}
	w.refresh[rel] = true
	return nil
}

func (w *Workspace) replay(t *Turn, rel string, apply bool, committedHeads map[string]string, write func(string, string) error) (*directWrite, error) {
	info, err := regular(w.Mount, rel)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(w.Mount)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !same(info, opened) {
		return nil, errors.New("overlay file changed during writeback")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxTextSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxTextSize || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		if !apply {
			return nil, nil
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if err := w.writeUnreviewed(t, rel, file, info.Mode()); err != nil {
			return nil, err
		}
		w.refresh[rel] = true
		return nil, nil
	}
	path := filepath.Join(w.Real, rel)
	current, err := regular(w.source, rel)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	committed := apply && w.isCommittedInHead(committedHeads, rel, data)
	// Existing files are replayed as text only. Keep the real file's mode.
	if current == nil && info.Mode().Perm()&0111 != 0 && !committed {
		return nil, errors.New("permission changes stay in the isolated workspace")
	}
	var original []byte
	if current != nil && current.Size() <= MaxTextSize {
		original, err = readFile(filepath.Join(w.source, rel))
		if err != nil {
			return nil, err
		}
		if bytes.Equal(original, data) {
			if apply || w.clone == nil {
				w.refresh[rel] = true
			}
			return nil, nil
		}
	}
	out := data
	sameDisk := w.sameEntry(t.real[rel], current)
	if !sameDisk {
		if !apply {
			if w.clone == nil {
				w.refresh[rel] = true
			}
			return nil, nil
		}
		merged := false
		if current != nil && current.Size() <= MaxTextSize {
			if base, ok := t.baseContent(w, rel); ok {
				if mergedBytes, ok, mergeErr := mergeFile(original, base, data); mergeErr == nil && ok {
					out = mergedBytes
					merged = true
					if bytes.Equal(original, out) {
						w.refresh[rel] = true
						return nil, nil
					}
				}
			}
		}
		if !merged {
			if current != nil && current.Size() > MaxTextSize {
				return nil, errors.New("workspace changed during the prompt; overlay copy kept")
			}
			// Overlapping concurrent edits cannot be merged cleanly;
			// export a patch against the current workspace contents for manual resolution or agent follow-up.
			baseline := &Turn{real: map[string]fs.FileInfo{rel: current}}
			patch, err := w.exportPatch(baseline, nil, []string{rel})
			if err != nil {
				return nil, fmt.Errorf("workspace file changed during the prompt; overlay copy kept; could not export conflict patch: %w", err)
			}
			return nil, fmt.Errorf("workspace file changed during the prompt; review the conflict patch at %s before applying it", patch)
		}
	}
	if apply {
		if sameDisk && committed {
			return &directWrite{rel: rel, data: out, mode: info.Mode()}, nil
		}
		if err := write(path, string(out)); err != nil {
			return nil, err
		}
	}
	if apply || w.clone == nil {
		w.refresh[rel] = true
	}
	return nil, nil
}

func (t *Turn) baseContent(w *Workspace, rel string) ([]byte, bool) {
	if t.real[rel] == nil {
		return nil, false
	}
	if data, ok := t.baseText[rel]; ok {
		return data, true
	}
	if t.baseDirty[rel] {
		return nil, false
	}
	bestRepo, bestGit, ok := innermostRepo(t.git, rel)
	if !ok || bestGit.headCommit == "" {
		return nil, false
	}
	localRel := rel
	if bestRepo != "." {
		localRel = strings.TrimPrefix(rel, bestRepo+string(filepath.Separator))
	}
	out, err := readGit(w.gitWorkspace(bestRepo).source, "show", bestGit.headCommit+":"+filepath.ToSlash(localRel))
	if err != nil || len(out) > MaxTextSize || !utf8.Valid(out) || bytes.IndexByte(out, 0) >= 0 {
		return nil, false
	}
	return out, true
}

func removableEntry(mode fs.FileMode) bool {
	return mode.IsRegular() || mode&fs.ModeSymlink != 0
}

// writeUnreviewed copies a binary or oversized file, or removes a file or symlink through
// scoped filesystem handles. Removing a symlink never follows its target.
func (w *Workspace) writeUnreviewed(t *Turn, rel string, source io.Reader, mode fs.FileMode) error {
	real, err := os.OpenRoot(w.source)
	if err != nil {
		return err
	}
	defer real.Close()
	if !filepath.IsLocal(rel) || rel == "." || excluded(rel) {
		return fs.ErrInvalid
	}
	parentPath := filepath.Dir(rel)
	dir := real
	for _, part := range strings.Split(parentPath, string(filepath.Separator)) {
		if part == "." {
			continue
		}
		info, err := dir.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			if source == nil {
				return nil // The requested deletion is already reflected in the real workspace.
			}
			if err := dir.Mkdir(part, 0755); err != nil {
				return err
			}
			info, err = dir.Lstat(part)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("unsafe workspace directory: %s", part)
		}
		next, err := dir.OpenRoot(part)
		if err != nil {
			return err
		}
		defer next.Close()
		actual, err := next.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			return fmt.Errorf("%s: workspace directory changed", rel)
		}
		dir = next
	}
	name := filepath.Base(rel)
	if source == nil {
		current, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !w.sameEntry(t.real[rel], current) {
			return errors.New("workspace changed during the prompt; overlay copy kept")
		}
		if !removableEntry(current.Mode()) {
			return errors.New("unsupported workspace file type")
		}
		err = dir.Remove(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	check := func() error {
		current, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			current, err = nil, nil
		}
		if err != nil {
			return err
		}
		if !w.sameEntry(t.real[rel], current) {
			return errors.New("workspace changed during the prompt; overlay copy kept")
		}
		if current != nil && !current.Mode().IsRegular() {
			return errors.New("unsupported workspace file type")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	perm := mode.Perm()
	if old := t.real[rel]; old != nil {
		perm = old.Mode().Perm()
	}
	temp := ".acprouter-copy-" + rand.Text()
	file, err := dir.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(temp)
	_, copyErr := io.Copy(file, source)
	if err := errors.Join(copyErr, file.Chmod(perm), file.Close()); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if t.real[rel] == nil {
		return dir.Link(temp, name)
	}
	return dir.Rename(temp, name)
}
