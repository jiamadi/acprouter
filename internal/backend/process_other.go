//go:build !unix

package backend

import (
	"context"
	"os"
	"os/exec"
)

func newProcessCommand(ctx context.Context, cwd string, args []string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = cwd
	return cmd, nil
}

func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Kill()
}
