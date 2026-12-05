//go:build !windows

package packageexec

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// isolateProcessTree starts cmd in its own process group and kills that whole group on cancellation,
// never the CLI's own process group.
func isolateProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Signal the negative PID to reach every process in the child group.
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		// The process group can already have exited when cancellation arrives.
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
