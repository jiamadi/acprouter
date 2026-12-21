package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// gitIndex captures staged paths, modes, object IDs, stages and index flags.
// The stat cache fields may change when another client runs git status.
func gitIndex(dir string) ([]byte, error) {
	return gitIndexFile(dir, "")
}

func gitIndexFile(dir, indexFile string) ([]byte, error) {
	var extraEnv []string
	if indexFile != "" {
		extraEnv = []string{"GIT_INDEX_FILE=" + indexFile}
	}
	out, err := readGitEnv(dir, extraEnv, "ls-files", "--stage", "--debug", "-z")
	if err != nil {
		return nil, fmt.Errorf("read Git index: %w", err)
	}
	var index bytes.Buffer
	for len(out) != 0 {
		entry, rest, ok := bytes.Cut(out, []byte{0})
		if !ok {
			return nil, errors.New("invalid Git index entry")
		}
		index.Write(entry)
		index.WriteByte(0)
		for i := 0; i < 5; i++ {
			var line []byte
			line, rest, ok = bytes.Cut(rest, []byte{'\n'})
			if !ok {
				return nil, errors.New("invalid Git index stats")
			}
			if i == 4 {
				_, flags, ok := bytes.Cut(line, []byte("\tflags: "))
				if !ok {
					return nil, errors.New("invalid Git index flags")
				}
				index.Write(flags)
				index.WriteByte(0)
			}
		}
		out = rest
	}
	return index.Bytes(), nil
}

func readGit(dir string, args ...string) ([]byte, error) {
	return readGitEnv(dir, nil, args...)
}

func readGitEnv(dir string, extraEnv []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir = dir
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	return cmd.Output()
}

func gitHeadCommit(dir string) string {
	return gitHeadCommitAt(dir, "")
}

func gitHeadCommitAt(workDir, gitDir string) string {
	var extraEnv []string
	if gitDir != "" {
		extraEnv = []string{"GIT_DIR=" + gitDir}
	}
	out, err := readGitEnv(workDir, extraEnv, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitCommittedBlob(workDir, gitDir, commit, rel string) ([]byte, bool) {
	out, err := readGitEnv(workDir, []string{"GIT_DIR=" + gitDir}, "cat-file", "blob", commit+":"+filepath.ToSlash(rel))
	if err != nil {
		return nil, false
	}
	return out, true
}

func gitDirtyPaths(dir string) ([]string, error) {
	out, err := readGit(dir, "status", "--porcelain=v1", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for len(out) != 0 {
		entry, rest, ok := bytes.Cut(out, []byte{0})
		if !ok {
			break
		}
		out = rest
		if len(entry) < 4 {
			continue
		}
		x, y := entry[0], entry[1]
		path := filepath.FromSlash(string(entry[3:]))
		paths = append(paths, path)
		// Renames and copies in -z format are followed by a second NUL-terminated original path.
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			_, rest, ok = bytes.Cut(out, []byte{0})
			if !ok {
				break
			}
			out = rest
		}
	}
	return paths, nil
}

// mergeFile performs a standalone 3-way text merge via git merge-file without touching .git.
// It returns (mergedBytes, true, nil) on clean merge, (nil, false, nil) on overlapping conflicts.
func mergeFile(ours, base, theirs []byte) ([]byte, bool, error) {
	if bytes.Equal(ours, base) {
		return theirs, true, nil
	}
	if bytes.Equal(theirs, base) || bytes.Equal(ours, theirs) {
		return ours, true, nil
	}
	dir, err := os.MkdirTemp("", "acprouter-merge-*")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)

	oursPath := filepath.Join(dir, "ours")
	basePath := filepath.Join(dir, "base")
	theirsPath := filepath.Join(dir, "theirs")
	for _, item := range []struct {
		path string
		data []byte
	}{
		{oursPath, ours},
		{basePath, base},
		{theirsPath, theirs},
	} {
		if err := os.WriteFile(item.path, item.data, 0600); err != nil {
			return nil, false, err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "merge-file", "-p", "-q", "-L", "workspace", "-L", "base", "-L", "agent", oursPath, basePath, theirsPath)
	out, err := cmd.Output()
	if err == nil {
		return out, true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() > 0 {
		return nil, false, nil
	}
	return nil, false, err
}
