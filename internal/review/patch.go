package review

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

func (w *Workspace) splitChanges(t *Turn, upper map[string]fs.FileInfo, changes []string) (deletions, writes []string, err error) {
	deleted := make(map[string]bool)
	for _, rel := range changes {
		target, opaque, whiteout := whiteoutTarget(rel, upper[rel])
		switch {
		case opaque, whiteout:
			if !filepath.IsLocal(target) || target == "." || excluded(target) {
				return nil, nil, fmt.Errorf("invalid overlay deletion: %s", rel)
			}
			info := t.real[target]
			if info == nil {
				continue
			}
			if !opaque && !info.IsDir() {
				deleted[target] = true
				continue
			}
			if !info.IsDir() {
				return nil, nil, fmt.Errorf("cannot export an opaque directory change: %s", rel)
			}
			// A directory whiteout or opaque marker hides the whole lower subtree. Writeback
			// operates on the original file entries, never on the directory.
			prefix := target + string(filepath.Separator)
			for path, entry := range t.real {
				if !entry.IsDir() && strings.HasPrefix(path, prefix) {
					_, err := os.Lstat(filepath.Join(w.Mount, path))
					if errors.Is(err, fs.ErrNotExist) {
						deleted[path] = true
					} else if err != nil {
						return nil, nil, err
					}
				}
			}
		default:
			writes = append(writes, rel)
		}
	}
	for rel, info := range t.upper {
		if upper[rel] != nil || t.real[rel] == nil {
			continue
		}
		if _, _, whiteout := whiteoutTarget(rel, info); whiteout {
			continue
		}
		_, err := os.Lstat(filepath.Join(w.Mount, rel))
		if errors.Is(err, fs.ErrNotExist) {
			deleted[rel] = true
		} else if err != nil {
			return nil, nil, err
		}
	}
	for rel := range deleted {
		deletions = append(deletions, rel)
	}
	slices.Sort(deletions)
	return deletions, writes, nil
}

func (w *Workspace) exportPatch(t *Turn, deletions, writes []string) (string, error) {
	source, err := os.OpenRoot(w.source)
	if err != nil {
		return "", err
	}
	defer source.Close()
	mount, err := os.OpenRoot(w.Mount)
	if err != nil {
		return "", err
	}
	defer mount.Close()

	file, err := os.CreateTemp("", "acprouter-review-*.patch")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		file.Close()
		if !keep {
			os.Remove(file.Name())
		}
	}()
	out := bufio.NewWriter(file)
	deleted := make(map[string]bool, len(deletions))
	for _, rel := range deletions {
		deleted[rel] = true
	}
	for _, rel := range append(slices.Clone(deletions), writes...) {
		if deleted[rel] {
			if _, err := mount.Lstat(rel); !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("%s: overlay deletion is inconsistent with the mounted workspace", rel)
			}
		}
		old, current, err := patchText(source, w.source, rel)
		if err != nil {
			return "", fmt.Errorf("%s: %w", rel, err)
		}
		if !w.sameEntry(t.real[rel], current) {
			return "", fmt.Errorf("%s: workspace file changed during the prompt; overlay copy kept", rel)
		}
		var next []byte
		var info fs.FileInfo
		if !deleted[rel] {
			next, info, err = patchText(mount, w.Mount, rel)
			if err != nil {
				return "", fmt.Errorf("%s: %w", rel, err)
			}
			if info == nil {
				return "", fmt.Errorf("%s: overlay file disappeared", rel)
			}
			if current == nil && info.Mode().Perm()&0111 != 0 {
				return "", fmt.Errorf("%s: permission changes stay in the isolated workspace", rel)
			}
			if current != nil && bytes.Equal(old, next) {
				continue
			}
		}
		writePatchEntry(out, rel, old, next, current, info)
	}
	if err := out.Flush(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	keep = true
	return file.Name(), nil
}

func patchText(root *os.Root, base, rel string) ([]byte, fs.FileInfo, error) {
	data, info, err := reviewFile(root, base, rel)
	if err == nil && (!utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0) {
		return nil, nil, errors.New("patch export requires UTF-8 text")
	}
	return data, info, err
}

func reviewFile(root *os.Root, base, rel string) ([]byte, fs.FileInfo, error) {
	info, err := regular(base, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	file, err := root.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !same(info, opened) {
		return nil, nil, errors.New("file changed while opening")
	}
	data, err := readTextBytes(file)
	if err != nil {
		return nil, nil, err
	}
	if closed, err := file.Stat(); err != nil || !same(info, closed) {
		return nil, nil, errors.New("file changed while reading")
	}
	return data, info, nil
}

func writePatchEntry(out io.Writer, rel string, old, next []byte, current, info fs.FileInfo) {
	a, b := patchPath("a/"+filepath.ToSlash(rel)), patchPath("b/"+filepath.ToSlash(rel))
	fmt.Fprintf(out, "diff --git %s %s\n", a, b)
	switch {
	case current == nil:
		fmt.Fprintln(out, "new file mode 100644")
		a = "/dev/null"
	case info == nil:
		mode := "100644"
		if current.Mode().Perm()&0100 != 0 {
			mode = "100755"
		}
		fmt.Fprintf(out, "deleted file mode %s\n", mode)
		b = "/dev/null"
	}
	if len(old) == 0 && len(next) == 0 {
		return
	}
	fmt.Fprintf(out, "--- %s\n+++ %s\n@@ -%s +%s @@\n", a, b, patchRange(old), patchRange(next))
	writePatchLines(out, '-', old)
	writePatchLines(out, '+', next)
}

func patchPath(path string) string {
	var out strings.Builder
	out.WriteByte('"')
	for i := 0; i < len(path); i++ {
		b := path[i]
		switch {
		case b == '"' || b == '\\':
			out.WriteByte('\\')
			out.WriteByte(b)
		case b < 32 || b >= 127:
			fmt.Fprintf(&out, "\\%03o", b)
		default:
			out.WriteByte(b)
		}
	}
	out.WriteByte('"')
	return out.String()
}

func patchRange(data []byte) string {
	if len(data) == 0 {
		return "0,0"
	}
	lines := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		lines++
	}
	return fmt.Sprintf("1,%d", lines)
}

func writePatchLines(out io.Writer, prefix byte, data []byte) {
	for len(data) != 0 {
		line, rest, newline := bytes.Cut(data, []byte{'\n'})
		fmt.Fprintf(out, "%c%s\n", prefix, line)
		if !newline {
			fmt.Fprintln(out, "\\ No newline at end of file")
		}
		data = rest
	}
}
