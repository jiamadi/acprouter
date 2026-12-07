//go:build !linux && !darwin

package review

import (
	"context"
	"errors"
)

func Check() error {
	return errors.New("acprouter Review workspaces require Linux or macOS")
}

func openPlatformWorkspace(context.Context, string, string, string) (*Workspace, error) {
	return nil, Check()
}
