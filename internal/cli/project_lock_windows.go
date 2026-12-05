//go:build windows

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// lockProjectDirectory serializes enrollment and explicit init without creating a file in the project.
// Windows cannot lock a directory handle, so the lock is a per-project file in the user's temp folder.
func lockProjectDirectory(root string) (*os.File, error) {
	// Confirm the project root exists before taking any lock.
	info, err := os.Stat(root)
	// A missing project cannot host a manifest transaction.
	if err != nil {
		return nil, err
	}
	// Only a directory can be a project root.
	if !info.IsDir() {
		return nil, &os.PathError{Op: "lock", Path: root, Err: windows.ERROR_DIRECTORY}
	}
	absolute, err := filepath.Abs(root)
	// An unresolvable path cannot select a stable lock.
	if err != nil {
		return nil, err
	}
	// Windows paths are case-insensitive, so equivalent spellings share one lock.
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(absolute))))
	dir := filepath.Join(os.TempDir(), "hostlier-locks")
	// The shared lock directory must exist before the lock file.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(sum[:16])+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	// An unopenable lock file cannot serialize edits.
	if err != nil {
		return nil, err
	}
	// Closing the handle releases the lock even if publishing fails.
	overlapped := new(windows.Overlapped)
	// Block until other hostlier processes release this project, as Unix flock does.
	if err := windows.LockFileEx(windows.Handle(lock.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, overlapped); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}
