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
	if w.lastReal != nil {
		synced, err := w.syncExternalChanges(real, upper)
		if err != nil {
			return nil, err
		}
		if synced {
			upper, err = snapshot(w.upper, true)
			if err != nil {
				return nil, err
			}
		}
	}
	w.lastReal = real
	git, baseText, baseDirty, err := w.beginGit(real)
	if err != nil {
		return nil, err
	}
	return &Turn{real: real, upper: upper, git: git, baseText: baseText, baseDirty: baseDirty}, nil
}

func (w *Workspace) refreshFile(rel string) error {
	path := filepath.Join(w.Mount, rel)
	realInfo, err := os.Lstat(filepath.Join(w.source, rel))
	if isMissingPathErr(err) {
		if _, err := os.Lstat(path); isMissingPathErr(err) {
			delete(w.refresh, rel)
			return nil
		} else if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !isMissingPathErr(err) {
			return err
		}
		delete(w.refresh, rel)
		return nil
	}
	if err != nil {
		return err
	}
	if realInfo.IsDir() {
		delete(w.refresh, rel)
	}
	return syncEntryIfDifferent(w.source, w.Mount, rel, realInfo, false)
}

func (w *Workspace) syncExternalChanges(real, upper map[string]fs.FileInfo) (bool, error) {
	synced := false

	// Process existing/added/modified real entries shallowest-first so parent directories exist before files.
	realRels := make([]string, 0, len(real))
	for rel := range real {
		if rel != "." && !w.refresh[rel] {
			realRels = append(realRels, rel)
		}
	}
	slices.Sort(realRels)
	for _, rel := range realRels {
		cur := real[rel]
		prev := w.lastReal[rel]
		if same(prev, cur) {
			continue
		}
		if cur.IsDir() && prev != nil && prev.IsDir() && prev.Mode().Perm() == cur.Mode().Perm() {
			continue
		}
		if hasUpperOverlay(upper, rel) {
			continue
		}
		if err := syncEntryIfDifferent(w.source, w.Mount, rel, cur, false); err != nil {
			return false, fmt.Errorf("sync %s: %w", rel, err)
		}
		if !cur.IsDir() {
			w.refresh[rel] = true
		}
		synced = true
	}

	// Process externally deleted paths deepest-first (files before directories) using os.Remove
	// so isolated agent-created files under a removed real directory are preserved.
	var deleted []string
	for rel := range w.lastReal {
		if rel != "." && real[rel] == nil && !w.refresh[rel] {
			deleted = append(deleted, rel)
		}
	}
	slices.Sort(deleted)
	for i := len(deleted) - 1; i >= 0; i-- {
		rel := deleted[i]
		if hasUpperOverlay(upper, rel) {
			continue
		}
		mountPath := filepath.Join(w.Mount, rel)
		if _, err := os.Lstat(mountPath); isMissingPathErr(err) {
			continue
		} else if err != nil {
			return false, fmt.Errorf("stat deleted %s: %w", rel, err)
		}
		err := os.Remove(mountPath)
		if err == nil || isMissingPathErr(err) {
			if err == nil {
				synced = true
			}
			continue
		}
		// Keep directories that still hold isolated upper files.
		if w.lastReal[rel].IsDir() {
			continue
		}
		return false, fmt.Errorf("remove %s: %w", rel, err)
	}
	return synced, nil
}

func hasUpperOverlay(upper map[string]fs.FileInfo, rel string) bool {
	if upper[rel] != nil {
		return true
	}
	dir := filepath.Dir(rel)
	if upper[filepath.Join(dir, ".wh."+filepath.Base(rel))] != nil {
		return true
	}
	for cur := dir; cur != "." && cur != string(filepath.Separator); cur = filepath.Dir(cur) {
		if upper[cur] != nil ||
			upper[filepath.Join(cur, ".wh..wh.opq")] != nil ||
			upper[filepath.Join(filepath.Dir(cur), ".wh."+filepath.Base(cur))] != nil {
			return true
		}
	}
	return upper[".wh..wh.opq"] != nil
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
	var failures []error
	for _, rel := range writes {
		if err := w.replay(t, rel, apply, write); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", rel, err))
		}
	}
	if len(failures) != 0 {
		return errors.Join(failures...)
	}
	if apply {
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
		return w.finishGit(t, true)
	}
	return nil
}

func (w *Workspace) deleteFile(t *Turn, rel string) error {
	if _, err := os.Lstat(filepath.Join(w.Mount, rel)); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("overlay deletion is inconsistent with the mounted workspace")
	}
	if err := w.writeUnreviewed(t, rel, nil, 0); err != nil {
		return err
	}
	w.refresh[rel] = true
	return nil
}

func (w *Workspace) replay(t *Turn, rel string, apply bool, write func(string, string) error) error {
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
		return w.writeUnreviewed(t, rel, file, info.Mode())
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
	var original []byte
	if current != nil {
		original, err = readFile(filepath.Join(w.source, rel))
		if err != nil {
			return err
		}
		if bytes.Equal(original, data) {
			w.refresh[rel] = true
			return nil
		}
	}
	out := data
	if !same(t.real[rel], current) {
		if !apply {
			return nil
		}
		merged := false
		if current != nil {
			if base, ok := t.baseContent(w, rel); ok {
				if mergedBytes, ok, mergeErr := mergeFile(original, base, data); mergeErr == nil && ok {
					out = mergedBytes
					merged = true
					if bytes.Equal(original, out) {
						w.refresh[rel] = true
						return nil
					}
				}
			}
		}
		if !merged {
			// Overlapping concurrent edits cannot be merged cleanly;
			// export a patch against the current workspace contents for manual resolution or agent follow-up.
			baseline := &Turn{real: map[string]fs.FileInfo{rel: current}}
			patch, err := w.exportPatch(baseline, nil, []string{rel})
			if err != nil {
				return fmt.Errorf("workspace file changed during the prompt; overlay copy kept; could not export conflict patch: %w", err)
			}
			return fmt.Errorf("workspace file changed during the prompt; review the conflict patch at %s before applying it", patch)
		}
	}
	if apply {
		if err := write(path, string(out)); err != nil {
			return err
		}
	}
	w.refresh[rel] = true
	return nil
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
	var bestRepo string
	var bestGit gitTurn
	for repoRel, g := range t.git {
		if repoRel != "." && !strings.HasPrefix(rel, repoRel+string(filepath.Separator)) {
			continue
		}
		if bestRepo == "" || len(repoRel) > len(bestRepo) {
			bestRepo = repoRel
			bestGit = g
		}
	}
	if bestRepo == "" || bestGit.headCommit == "" {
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

// writeUnreviewed copies a regular binary file or deletes a binary file through scoped filesystem handles,
// preserving existing file permissions.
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
		if errors.Is(err, fs.ErrNotExist) && source != nil {
			if err := dir.Mkdir(part, 0755); err != nil {
				return err
			}
			info, err = dir.Lstat(part)
		}
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%s: unsafe workspace directory", rel)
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
	check := func() error {
		current, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			current, err = nil, nil
		}
		if err != nil {
			return err
		}
		if !same(t.real[rel], current) || (current != nil && !current.Mode().IsRegular()) {
			return fmt.Errorf("%s: workspace changed during the prompt; overlay copy kept", rel)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if source == nil {
		return dir.Remove(name)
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
