package session

import (
	"errors"
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

func lockSessionFile(file *os.File) (unlock func(), contended bool, err error) {
	handle := windows.Handle(file.Fd())
	var offset windows.Overlapped
	// All session claimants lock the first byte, even while the lock file is empty.
	err = windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset)
	if err != nil {
		return nil, errors.Is(err, windows.ERROR_LOCK_VIOLATION), err
	}
	var release sync.Once
	return func() {
		release.Do(func() {
			var offset windows.Overlapped
			_ = windows.UnlockFileEx(handle, 0, 1, 0, &offset)
			_ = file.Close()
		})
	}, false, nil
}
