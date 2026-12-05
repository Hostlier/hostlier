//go:build !windows

package artifact

import "syscall"

// filesystemSpace reports total blocks, unprivileged-available blocks and block size for root's filesystem.
func filesystemSpace(root string) (blocks, available uint64, blockSize int64, err error) {
	var stat syscall.Statfs_t
	// An unreadable filesystem cannot prove space for a new image.
	if err := syscall.Statfs(root, &stat); err != nil {
		return 0, 0, 0, err
	}
	return uint64(stat.Blocks), uint64(stat.Bavail), int64(stat.Bsize), nil
}
