package review

import (
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// checkoutPaths identifies file changes attributable to a switch rather than
// independent edits. The mounted file must match the destination index blob.
func (w *Workspace) checkoutPaths(t *Turn, deletions, writes []string) (map[string]bool, error) {
	automatic := make(map[string]bool)
	for rel, baseline := range t.git {
		if baseline.head == nil {
			continue
		}
		repo := w.gitWorkspace(rel)
		head, err := gitHead(repo.Mount)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(head, baseline.head) {
			continue
		}
		index, err := gitIndex(repo.Mount)
		if err != nil {
			return nil, err
		}
		before, after := stagedPaths(baseline.index), stagedPaths(index)
		tree, err := readGit(repo.Mount, "ls-tree", "-r", "-z", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("%s: read destination Git tree: %w", rel, err)
		}
		target := make(map[string]string)
		for entry := range bytes.SplitSeq(tree, []byte{0}) {
			meta, path, ok := bytes.Cut(entry, []byte{'\t'})
			if !ok {
				continue
			}
			mode, kindAndObject, _ := bytes.Cut(meta, []byte{' '})
			_, object, _ := bytes.Cut(kindAndObject, []byte{' '})
			target[string(path)] = string(mode) + " " + string(object) + " 0"
		}
		for _, path := range deletions {
			local, ok := Relative(repo.source, filepath.Join(w.source, path))
			if ok && before[local] != nil && after[local] == nil && target[local] == "" {
				automatic[path] = true
			}
		}
		for _, path := range writes {
			local, ok := Relative(repo.source, filepath.Join(w.source, path))
			if !ok || after[local] == nil || bytes.Equal(before[local], after[local]) {
				continue
			}
			if string(after[local]) != target[local] {
				return nil, fmt.Errorf("%s: staged edits differ from the checkout target; overlay copy kept", path)
			}
			if err := w.verifyCheckoutFile(path, string(after[local])); err != nil {
				return nil, err
			}
			automatic[path] = true
		}
	}
	return automatic, nil
}

func (w *Workspace) verifyCheckoutFile(rel, entry string) error {
	mode, object, found := strings.Cut(entry, " ")
	if !found || (mode != "100644" && mode != "100755") || !strings.HasSuffix(object, " 0") {
		return fmt.Errorf("%s: unsupported Git checkout entry", rel)
	}
	object = strings.TrimSuffix(object, " 0")
	var digest hash.Hash
	switch len(object) {
	case 40:
		digest = sha1.New() // Git object identity, not authentication.
	case 64:
		digest = sha256.New()
	default:
		return fmt.Errorf("%s: invalid Git object ID", rel)
	}
	root, err := os.OpenRoot(w.Mount)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := regular(w.Mount, rel)
	if err != nil {
		return err
	}
	file, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !same(info, actual) {
		return fmt.Errorf("%s: checkout file changed during inspection", rel)
	}
	fmt.Fprintf(digest, "blob %d\x00", info.Size())
	if _, err := io.Copy(digest, file); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != object || (info.Mode()&0100 != 0) != (mode == "100755") {
		return fmt.Errorf("%s: checked-out file has additional edits or a Git filter; overlay copy kept", rel)
	}
	return nil
}

// writeUnreviewed copies a regular file through scoped filesystem handles.
// Existing permissions are preserved, except for checkout's Git executable bit.
func (w *Workspace) writeUnreviewed(t *Turn, rel string, source io.Reader, mode fs.FileMode, checkout bool) error {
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
		if checkout {
			perm &^= 0111
			if mode&0100 != 0 {
				perm |= (perm & 0444) >> 2
			}
		}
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
