//go:build !windows

package session

import (
	"errors"
	"os"
	"syscall"
)

func lockSessionFile(file *os.File) (unlock func(), contended bool, err error) {
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return nil, errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK), err
	}
	return func() { _ = file.Close() }, false, nil
}
