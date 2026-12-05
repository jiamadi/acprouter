package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// gitIndex captures staged paths, modes, object IDs, stages and index flags.
// The stat cache fields may change when another client runs git status.
func gitIndex(dir string) ([]byte, error) {
	out, err := readGit(dir, "ls-files", "--stage", "--debug", "-z")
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir = dir
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	return cmd.Output()
}

func stagedPaths(index []byte) map[string][]byte {
	paths := make(map[string][]byte)
	for len(index) != 0 {
		entry, rest, _ := bytes.Cut(index, []byte{0})
		_, index, _ = bytes.Cut(rest, []byte{0})
		header, path, _ := bytes.Cut(entry, []byte{'\t'})
		paths[string(path)] = append(paths[string(path)], header...)
	}
	return paths
}
