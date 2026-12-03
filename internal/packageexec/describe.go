package packageexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hostlier/pkg/workflow"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Describe discovers public metadata through the same verified snapshot as lifecycle execution.
func (r Runner) Describe(ctx context.Context, name string) (workflow.Capability, error) {
	path, cleanup, err := r.localSnapshot(name)
	// Unsafe installations never participate in discovery.
	if err != nil {
		return workflow.Capability{}, err
	}
	defer cleanup()
	return r.describeSnapshot(ctx, path, name)
}

func (r Runner) describeSnapshot(ctx context.Context, path, name string) (workflow.Capability, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, path, "describe")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	command.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C", "HOME=" + filepath.Dir(path)}
	command.Stderr = io.Discard
	command.WaitDelay = time.Second
	output := &limitedOutput{limit: 1048576}
	command.Stdout = output
	// Ignore private child diagnostics and bound metadata before decoding.
	if command.Run() != nil || output.overflow {
		return workflow.Capability{}, errors.New("package discovery failed")
	}
	return decodeCapability(output.Bytes(), name)
}

// decodeCapability accepts exactly one compatible public contract for the installed identity.
func decodeCapability(raw []byte, name string) (workflow.Capability, error) {
	var capability workflow.Capability
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	// Missing schemas, identity mismatches and trailing documents invalidate discovery.
	if decoder.Decode(&capability) != nil || decoder.Decode(new(any)) != io.EOF || capability.Version != 1 || capability.Name != name || capability.ConfigSchema == nil || capability.OutputSchema == nil {
		return workflow.Capability{}, errors.New("invalid package capability")
	}
	return capability, nil
}
