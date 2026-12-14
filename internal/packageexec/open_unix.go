//go:build !windows

package packageexec

import (
	"errors"
	"os"
	"syscall"

	"hostlier/internal/fsguard"
)

// openVerifiedRegular opens path without following symlinks and validates fstat metadata on the open descriptor.
func openVerifiedRegular(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errors.New("cannot open package")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !protected(path, info, fsguard.Contents) || !fsguard.Executable(info) {
		_ = file.Close()
		return nil, errors.New("package is missing or unsafe")
	}
	return file, nil
}
