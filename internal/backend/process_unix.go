//go:build unix

package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// newProcessCommand enters cwd after execve("/bin/sh") rather than setting cmd.Dir.
// Otherwise Go's pre-exec chdir inside fork can issue a FUSE lookup on cwd while the
// parent process's FUSE server goroutines are paused (for example under -race), causing
// a kernel_clone <-> request_wait_answer deadlock.
func newProcessCommand(ctx context.Context, cwd string, args []string) (*exec.Cmd, error) {
	info, err := os.Stat(cwd)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", cwd)
	}
	if !strings.Contains(args[0], "/") {
		if _, err := exec.LookPath(args[0]); err != nil {
			return nil, err
		}
	}
	shArgs := append([]string{"-c", `cd -- "$1" && shift && exec "$@"`, "sh", cwd}, args...)
	cmd := exec.CommandContext(ctx, "/bin/sh", shArgs...)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	return cmd, nil
}

func killProcessGroup(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	if err := syscall.Kill(-proc.Pid, syscall.SIGKILL); err == nil || err == syscall.ESRCH {
		return nil
	}
	return proc.Kill()
}
