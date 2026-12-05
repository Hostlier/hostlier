//go:build windows

package artifact

import "golang.org/x/sys/windows"

// filesystemSpace reports the volume's total and caller-available bytes as one-byte blocks.
func filesystemSpace(root string) (blocks, available uint64, blockSize int64, err error) {
	path, err := windows.UTF16PtrFromString(root)
	// Paths with NUL bytes cannot name a Windows volume.
	if err != nil {
		return 0, 0, 0, err
	}
	var free, size, totalFree uint64
	// An unreadable volume cannot prove space for a new image.
	if err := windows.GetDiskFreeSpaceEx(path, &free, &size, &totalFree); err != nil {
		return 0, 0, 0, err
	}
	return size, free, 1, nil
}
