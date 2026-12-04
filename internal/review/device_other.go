//go:build !linux

package review

import (
	"errors"
	"os"
)

func sameDevice(_, _ os.FileInfo) bool { return false }

func ensureUserDir(string) error { return errors.New("unsupported platform") }

func tryFlock(string) (*os.File, bool, error) { return nil, false, nil }
