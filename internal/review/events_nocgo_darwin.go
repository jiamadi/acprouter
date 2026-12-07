//go:build !cgo

package review

import "errors"

// Check reports that macOS Review needs a build with the FSEvents bridge.
func Check() error {
	return errors.New("macOS Review requires an acprouter build with CGO_ENABLED=1")
}

func watchCloneSource(string) (cloneWatcher, error) {
	return nil, Check()
}
