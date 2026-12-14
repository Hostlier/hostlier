//go:build !windows

package protected

import (
	"os"
	"syscall"
)

// ownedByTrustedUser verifies that a directory or bundle entry is owned by the current effective user or root.
func ownedByTrustedUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	euid := uint32(os.Geteuid())
	return stat.Uid == euid || stat.Uid == 0
}
