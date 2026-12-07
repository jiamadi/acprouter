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
	"strings"
	"syscall"
	"unicode/utf8"
)

func isGitPath(rel string) bool {
	return rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator))
}

func isMissingPathErr(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func hasGitDir(root string) (bool, error) {
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.IsDir(), nil
}

func snapshotGit(gitRoot string) (map[string]fs.FileInfo, error) {
	info, err := os.Lstat(gitRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]fs.FileInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	files := make(map[string]fs.FileInfo)
	err = filepath.WalkDir(gitRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relFromGit, err := filepath.Rel(gitRoot, path)
		if err != nil {
			return err
		}
		if relFromGit == "." {
			return nil
		}
		rel := filepath.Join(".git", relFromGit)
		files[rel], err = entry.Info()
		return err
	})
	return files, err
}

func sameGitSnapshotEntry(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.IsDir() && b.IsDir() {
		return a.Mode().Perm() == b.Mode().Perm()
	}
	return same(a, b)
}

func sameGitBaseline(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.IsDir() && b.IsDir() {
		return true
	}
	return same(a, b)
}

func whiteoutTarget(rel string, info fs.FileInfo) (target string, isOpaque, isWhiteout bool) {
	base := filepath.Base(rel)
	if base == ".wh..wh.opq" {
		return filepath.Dir(rel), true, true
	}
	if strings.HasPrefix(base, ".wh.") {
		return filepath.Join(filepath.Dir(rel), strings.TrimPrefix(base, ".wh.")), false, true
	}
	if info != nil && info.Mode()&fs.ModeCharDevice != 0 {
		return rel, false, true
	}
	return "", false, false
}

// ensureSafeGitPath rejects any .git path under sourceRoot reached via a symlink.
// .git can reference worktrees or alternates outside the repository, so symlinks must never be followed.
func ensureSafeGitPath(sourceRoot, rel string) error {
	if !isGitPath(rel) || rel == ".git" {
		return fmt.Errorf("invalid git path: %s", rel)
	}
	parts := strings.Split(filepath.Dir(rel), string(filepath.Separator))
	cur := sourceRoot
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if isMissingPathErr(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("git path traverses symlink: %s", rel)
		}
	}
	return nil
}

func isGitObjectPath(rel string) bool {
	prefix := filepath.Join(".git", "objects") + string(filepath.Separator)
	return strings.HasPrefix(rel, prefix)
}

type gitTurn struct {
	upperGit, realGit map[string]fs.FileInfo
	head              []byte
	headCommit        string
	index             []byte
}

func (w *Workspace) gitWorkspace(rel string) *Workspace {
	return &Workspace{
		source: filepath.Join(w.source, rel),
		upper:  filepath.Join(w.upper, rel),
		Mount:  filepath.Join(w.Mount, rel),
	}
}

func (w *Workspace) beginGit(real map[string]fs.FileInfo) (map[string]gitTurn, map[string][]byte, map[string]bool, error) {
	var roots []string
	for rel, info := range real {
		if info.IsDir() {
			roots = append(roots, rel)
		}
	}
	slices.Sort(roots)
	git := make(map[string]gitTurn)
	baseText := make(map[string][]byte)
	baseDirty := make(map[string]bool)
	for _, rel := range roots {
		repo := w.gitWorkspace(rel)
		hasGit, err := hasGitDir(repo.source)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		// Keep root-level git init working even when .git does not exist yet.
		if !hasGit && rel != "." {
			continue
		}
		realGit, err := snapshotGit(filepath.Join(repo.source, ".git"))
		if err != nil {
			return nil, nil, nil, err
		}
		if realGit == nil {
			continue
		}
		head, err := gitHead(repo.source)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := repo.refreshGit(realGit); err != nil {
			return nil, nil, nil, fmt.Errorf("refresh %s: %w", filepath.Join(rel, ".git"), err)
		}
		upperGit, err := snapshotGit(filepath.Join(repo.upper, ".git"))
		if err != nil {
			return nil, nil, nil, err
		}
		var index []byte
		if realGit[filepath.Join(".git", "index")] != nil {
			index, err = gitIndex(repo.source)
			if err != nil {
				return nil, nil, nil, err
			}
		}
		var headCommit string
		if hasGit {
			headCommit = gitHeadCommit(repo.source)
			if dirtyPaths, err := gitDirtyPaths(repo.source); err == nil {
				for _, localRel := range dirtyPaths {
					wsRel := localRel
					if rel != "." {
						wsRel = filepath.Join(rel, localRel)
					}
					baseDirty[wsRel] = true
					if info := real[wsRel]; info != nil && info.Mode().IsRegular() && info.Size() <= MaxTextSize {
						if data, err := readFile(filepath.Join(w.source, wsRel)); err == nil && utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 {
							baseText[wsRel] = data
						}
					}
				}
			}
		}
		git[rel] = gitTurn{upperGit: upperGit, realGit: realGit, head: head, headCommit: headCommit, index: index}
	}
	return git, baseText, baseDirty, nil
}

func gitHead(dir string) ([]byte, error) {
	rel := filepath.Join(".git", "HEAD")
	if err := ensureSafeGitPath(dir, rel); err != nil && !isMissingPathErr(err) {
		return nil, err
	}
	head, err := readFile(filepath.Join(dir, rel))
	if isMissingPathErr(err) {
		return nil, nil
	}
	return head, err
}

func (w *Workspace) finishGit(t *Turn, apply bool) error {
	roots := make([]string, 0, len(t.git))
	for rel := range t.git {
		roots = append(roots, rel)
	}
	slices.Sort(roots)
	for _, rel := range roots {
		repo := w.gitWorkspace(rel)
		baseline := t.git[rel]
		// Linked worktrees use a .git file, which points outside the overlay.
		if baseline.realGit == nil {
			continue
		}
		if err := repo.syncGit(baseline, apply); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	return nil
}

func (w *Workspace) refreshGit(realGit map[string]fs.FileInfo) error {
	hasDir, err := hasGitDir(w.source)
	if err != nil || !hasDir {
		return err
	}
	upperGit, err := snapshotGit(filepath.Join(w.upper, ".git"))
	if err != nil {
		return err
	}
	if len(upperGit) > 0 {
		rels := make([]string, 0, len(upperGit))
		for rel := range upperGit {
			rels = append(rels, rel)
		}
		slices.Sort(rels)

		for _, rel := range rels {
			target, isOpaque, isWhiteout := whiteoutTarget(rel, upperGit[rel])
			if !isWhiteout {
				continue
			}
			if isOpaque {
				if err := w.restoreMissingFromSource(target); err != nil {
					return err
				}
				continue
			}
			if err := w.restoreEntryToMount(target); err != nil {
				return err
			}
		}
		for _, rel := range rels {
			if _, _, isWhiteout := whiteoutTarget(rel, upperGit[rel]); isWhiteout {
				continue
			}
			realInfo, err := os.Lstat(filepath.Join(w.source, rel))
			if isMissingPathErr(err) {
				if _, mErr := os.Lstat(filepath.Join(w.Mount, rel)); mErr == nil {
					if err := os.RemoveAll(filepath.Join(w.Mount, rel)); err != nil {
						return err
					}
				}
				continue
			}
			if err != nil {
				return err
			}
			if err := syncEntryIfDifferent(w.source, w.Mount, rel, realInfo, false); err != nil {
				return err
			}
		}
	}

	// fuse-overlayfs can hide newly added or updated files in real .git behind cached lower dentries;
	// diff and copy them explicitly so the agent sees external commits inside the mount.
	if len(realGit) == 0 {
		return nil
	}
	realRels := make([]string, 0, len(realGit))
	for rel := range realGit {
		realRels = append(realRels, rel)
	}
	slices.Sort(realRels)
	for _, rel := range realRels {
		realInfo := realGit[rel]
		mountInfo, mountErr := os.Lstat(filepath.Join(w.Mount, rel))
		if mountErr == nil && upperGit[rel] == nil && isGitObjectPath(rel) &&
			realInfo.Mode().IsRegular() && mountInfo.Mode().IsRegular() &&
			realInfo.Size() == mountInfo.Size() {
			continue
		}
		if err := syncEntryIfDifferent(w.source, w.Mount, rel, realInfo, false); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workspace) restoreMissingFromSource(dirRel string) error {
	srcDir := filepath.Join(w.source, dirRel)
	info, err := os.Lstat(srcDir)
	if isMissingPathErr(err) || (err == nil && !info.IsDir()) {
		return nil
	}
	if err != nil {
		return err
	}
	return filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		sub, err := filepath.Rel(w.source, path)
		if err != nil {
			return err
		}
		if sub == dirRel {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(w.Mount, sub)); isMissingPathErr(err) {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return syncEntryIfDifferent(w.source, w.Mount, sub, info, false)
		}
		return nil
	})
}

func (w *Workspace) restoreEntryToMount(target string) error {
	srcPath := filepath.Join(w.source, target)
	info, err := os.Lstat(srcPath)
	if isMissingPathErr(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := syncEntryIfDifferent(w.source, w.Mount, target, info, false); err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	return w.restoreMissingFromSource(target)
}

// syncGit copies .git changes made inside the overlay back to the real repository
// (for example, when the agent runs git add / git commit in the isolated workspace).
// Each target is checked against the turn baseline; if real .git changed externally, the overlay copy is kept and an error is returned.
func (w *Workspace) syncGit(t gitTurn, apply bool) error {
	sourceInfo, err := os.Lstat(filepath.Join(w.source, ".git"))
	if err == nil && !sourceInfo.IsDir() {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	upperGit, err := snapshotGit(filepath.Join(w.upper, ".git"))
	if err != nil || upperGit == nil {
		return err
	}

	var changed []string
	for rel, info := range upperGit {
		if !sameGitSnapshotEntry(t.upperGit[rel], info) {
			changed = append(changed, rel)
		}
	}

	var deletedTargets []string
	for rel, prevInfo := range t.upperGit {
		if _, exists := upperGit[rel]; exists {
			continue
		}
		if _, _, isWhiteout := whiteoutTarget(rel, prevInfo); isWhiteout {
			continue
		}
		if _, err := os.Lstat(filepath.Join(w.Mount, rel)); isMissingPathErr(err) {
			deletedTargets = append(deletedTargets, rel)
		}
	}

	if len(changed) == 0 && len(deletedTargets) == 0 {
		return nil
	}
	head, err := gitHead(w.source)
	if err != nil {
		return err
	}
	if !bytes.Equal(head, t.head) {
		return errors.New("real Git HEAD changed during the prompt")
	}
	slices.Sort(changed)
	slices.Sort(deletedTargets)

	deletions := make(map[string]bool)
	var opaqueDirs []string
	var entries []string

	for _, rel := range changed {
		if err := ensureSafeGitPath(w.source, rel); err != nil {
			return err
		}
		target, isOpaque, isWhiteout := whiteoutTarget(rel, upperGit[rel])
		if !isWhiteout {
			entries = append(entries, rel)
			continue
		}
		if isOpaque {
			opaqueDirs = append(opaqueDirs, target)
			continue
		}
		if err := ensureSafeGitPath(w.source, target); err != nil {
			return err
		}
		deletions[target] = true
	}
	for _, target := range deletedTargets {
		if err := ensureSafeGitPath(w.source, target); err != nil {
			return err
		}
		deletions[target] = true
	}

	for _, dirRel := range opaqueDirs {
		extra, err := w.opaqueDeletions(dirRel)
		if err != nil {
			return err
		}
		for _, target := range extra {
			deletions[target] = true
		}
	}

	deletionList := make([]string, 0, len(deletions))
	for target := range deletions {
		deletionList = append(deletionList, target)
	}
	slices.Sort(deletionList)

	indexPath := filepath.Join(".git", "index")
	if apply && (slices.Contains(entries, indexPath) || slices.Contains(deletionList, indexPath)) {
		if info, err := os.Lstat(filepath.Join(w.source, ".git")); err == nil && info.IsDir() {
			root, err := os.OpenRoot(filepath.Join(w.source, ".git"))
			if err != nil {
				return err
			}
			defer root.Close()
			lock, err := root.OpenFile("index.lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return fmt.Errorf("lock Git index for synchronization: %w", err)
			}
			defer func() {
				_ = lock.Close()
				_ = root.Remove("index.lock")
			}()
		}
	}

	// Validate every target against the turn-start baseline before modifying real .git.
	// If real .git was modified externally in the meantime, preserve the overlay copy and report an error.
	for _, target := range deletionList {
		if err := validateGitSubtreeBaseline(w.source, target, t.realGit); err != nil {
			return err
		}
	}
	for _, rel := range entries {
		current, err := os.Lstat(filepath.Join(w.source, rel))
		if err != nil && !isMissingPathErr(err) {
			return err
		}
		if isMissingPathErr(err) {
			current = nil
		}
		if !sameGitBaseline(t.realGit[rel], current) {
			if rel != filepath.Join(".git", "index") || t.realGit[rel] == nil || current == nil {
				return fmt.Errorf("%s: workspace .git changed during the prompt; overlay copy kept", rel)
			}
			index, err := gitIndex(w.source)
			if err != nil {
				return err
			}
			if !bytes.Equal(index, t.index) {
				return fmt.Errorf("%s: staged entries changed during the prompt; overlay copy kept", rel)
			}
		}
		if current != nil && current.IsDir() && !upperGit[rel].IsDir() {
			if err := validateGitSubtreeBaseline(w.source, rel, t.realGit); err != nil {
				return err
			}
		}
	}

	if !apply {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(w.source, ".git"), 0755); err != nil {
		return err
	}
	// Delete deepest paths first (files before directories) so non-empty directories can be removed cleanly.
	for i := len(deletionList) - 1; i >= 0; i-- {
		if err := os.RemoveAll(filepath.Join(w.source, deletionList[i])); err != nil {
			return err
		}
	}
	for _, rel := range entries {
		info := upperGit[rel]
		if !info.IsDir() {
			continue
		}
		dst := filepath.Join(w.source, rel)
		if current, err := os.Lstat(dst); err == nil && !current.IsDir() {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
			return err
		}
	}
	for _, rel := range entries {
		info := upperGit[rel]
		if info.IsDir() {
			continue
		}
		if err := syncEntryIfDifferent(w.upper, w.source, rel, info, true); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workspace) opaqueDeletions(dirRel string) ([]string, error) {
	srcDir := filepath.Join(w.source, dirRel)
	dirEntries, err := os.ReadDir(srcDir)
	if isMissingPathErr(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, entry := range dirEntries {
		target := filepath.Join(dirRel, entry.Name())
		if _, err := os.Lstat(filepath.Join(w.Mount, target)); isMissingPathErr(err) {
			if err := ensureSafeGitPath(w.source, target); err != nil {
				return nil, err
			}
			removed = append(removed, target)
		}
	}
	return removed, nil
}

func validateGitSubtreeBaseline(sourceRoot, target string, realGit map[string]fs.FileInfo) error {
	current, err := os.Lstat(filepath.Join(sourceRoot, target))
	if err != nil && !isMissingPathErr(err) {
		return err
	}
	if isMissingPathErr(err) {
		current = nil
	}
	if !sameGitBaseline(realGit[target], current) {
		return fmt.Errorf("%s: workspace .git changed during the prompt; overlay copy kept", target)
	}
	prefix := target + string(filepath.Separator)
	if current != nil && current.IsDir() {
		err := filepath.WalkDir(filepath.Join(sourceRoot, target), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			sub, err := filepath.Rel(sourceRoot, path)
			if err != nil {
				return err
			}
			if sub == target {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !sameGitBaseline(realGit[sub], info) {
				return fmt.Errorf("%s: workspace .git changed during the prompt; overlay copy kept", sub)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for rel := range realGit {
		if !strings.HasPrefix(rel, prefix) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(sourceRoot, rel)); isMissingPathErr(err) {
			return fmt.Errorf("%s: workspace .git changed during the prompt; overlay copy kept", rel)
		}
	}
	return nil
}

func syncEntryIfDifferent(srcRoot, dstRoot, rel string, srcInfo fs.FileInfo, atomic bool) error {
	srcPath := filepath.Join(srcRoot, rel)
	dstPath := filepath.Join(dstRoot, rel)

	if err := os.MkdirAll(filepath.Dir(dstPath), 0755); err != nil {
		return err
	}
	dstInfo, dstErr := os.Lstat(dstPath)
	if dstErr != nil && !isMissingPathErr(dstErr) {
		return dstErr
	}
	if isMissingPathErr(dstErr) {
		dstInfo = nil
	}

	if srcInfo.IsDir() {
		if dstInfo != nil && dstInfo.IsDir() && dstInfo.Mode().Perm() == srcInfo.Mode().Perm() {
			return nil
		}
		if dstInfo != nil && !dstInfo.IsDir() {
			if err := os.Remove(dstPath); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(dstPath, srcInfo.Mode().Perm()); err != nil {
			return err
		}
		return os.Chmod(dstPath, srcInfo.Mode().Perm())
	}

	if srcInfo.Mode()&fs.ModeSymlink != 0 {
		linkTarget, err := os.Readlink(srcPath)
		if err != nil {
			return err
		}
		if dstInfo != nil && dstInfo.Mode()&fs.ModeSymlink != 0 {
			if existing, err := os.Readlink(dstPath); err == nil && existing == linkTarget {
				return nil
			}
		}
		if dstInfo != nil {
			if err := os.RemoveAll(dstPath); err != nil {
				return err
			}
		}
		return os.Symlink(linkTarget, dstPath)
	}

	if !srcInfo.Mode().IsRegular() {
		return nil
	}

	if dstInfo != nil && dstInfo.IsDir() {
		if err := os.RemoveAll(dstPath); err != nil {
			return err
		}
		dstInfo = nil
	}
	if dstInfo != nil && dstInfo.Mode().IsRegular() &&
		dstInfo.Size() == srcInfo.Size() &&
		dstInfo.Mode().Perm() == srcInfo.Mode().Perm() {
		sameBytes, err := filesEqual(srcPath, dstPath)
		if err == nil && sameBytes {
			return nil
		}
	}
	if atomic {
		return copyFileAtomic(srcPath, dstPath, srcInfo.Mode().Perm())
	}
	return copyFileTruncate(srcPath, dstPath, srcInfo.Mode().Perm())
}

func filesEqual(a, b string) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()

	var bufA, bufB [32 * 1024]byte
	for {
		na, errA := io.ReadFull(fa, bufA[:])
		nb, errB := io.ReadFull(fb, bufB[:])
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false, nil
		}
		if errA == io.EOF && errB == io.EOF {
			return true, nil
		}
		if (errA == io.EOF || errA == io.ErrUnexpectedEOF) && (errB == io.EOF || errB == io.ErrUnexpectedEOF) {
			return errA == errB, nil
		}
		if errA != nil {
			return false, errA
		}
		if errB != nil {
			return false, errB
		}
	}
}

func copyFileTruncate(srcPath, dstPath string, perm fs.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	chmodErr := dst.Chmod(perm)
	closeErr := dst.Close()
	return errors.Join(copyErr, chmodErr, closeErr)
}

func copyFileAtomic(srcPath, dstPath string, perm fs.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".acprouter-sync-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	keep = true
	return nil
}
