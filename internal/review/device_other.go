//go:build !linux

package review

import "os"

func sameDevice(_, _ os.FileInfo) bool { return false }
