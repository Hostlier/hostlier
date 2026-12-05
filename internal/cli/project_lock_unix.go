//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// lockProjectDirectory serializes enrollment and explicit init without creating a lock file.
func lockProjectDirectory(root string) (*os.File, error) {
	dir, err := os.Open(root)
	// A missing project cannot host a manifest transaction.
	if err != nil {
		return nil, err
	}
	// Closing the descriptor releases the lock even if publishing fails.
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}
