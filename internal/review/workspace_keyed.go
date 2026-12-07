//go:build linux || darwin

package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

func prepareWorkspaceDir(baseDir, key string, clean func(string) error) (string, *os.File, error) {
	if key != "" {
		base := filepath.Join(baseDir, fmt.Sprintf("acprouter-%d", os.Getuid()))
		if err := ensureUserDir(base); err == nil {
			sum := sha256.Sum256([]byte(key))
			id := hex.EncodeToString(sum[:8])
			lockFile, ok, lockErr := tryFlock(filepath.Join(base, id+".lock"))
			if lockErr == nil && ok {
				dir := filepath.Join(base, id)
				if err := clean(dir); err != nil {
					_ = lockFile.Close()
					return "", nil, err
				}
				return dir, lockFile, nil
			}
		}
	}
	dir, err := os.MkdirTemp(baseDir, "acprouter-")
	return dir, nil, err
}
