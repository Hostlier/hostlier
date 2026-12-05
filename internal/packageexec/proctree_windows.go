//go:build windows

package packageexec

import (
	"os/exec"
	"strconv"
	"syscall"
)

// isolateProcessTree starts cmd in a new process group and kills its whole process tree on cancellation.
func isolateProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	// Kill the child and all its descendants.
	cmd.Cancel = func() error {
		// taskkill /T terminates the hook and every process it started.
		if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run(); err != nil {
			// Fall back to the direct child when the tree is already gone or taskkill is unavailable.
			return cmd.Process.Kill()
		}
		return nil
	}
}
