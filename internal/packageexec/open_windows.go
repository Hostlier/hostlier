//go:build windows

package packageexec

import (
	"errors"
	"os"

	"hostlier/internal/fsguard"
)

// openVerifiedRegular opens path after validating metadata on Windows.
func openVerifiedRegular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !protected(path, info, fsguard.Contents) || !fsguard.Executable(info) {
		return nil, errors.New("package is missing or unsafe")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open package")
	}
	finfo, err := file.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		_ = file.Close()
		return nil, errors.New("package is missing or unsafe")
	}
	return file, nil
}
