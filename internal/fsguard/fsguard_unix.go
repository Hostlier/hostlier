//go:build !windows

package fsguard

import (
	"os"
	"syscall"
)

// restrictToOwner applies owner-only permission bits.
func restrictToOwner(path string, dir bool) error {
	// Directories need the search bit so the owner can still enter them.
	if dir {
		return os.Chmod(path, 0o700)
	}
	return os.Chmod(path, 0o600)
}

func trustedOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return stat.Uid == uint32(os.Geteuid()) || stat.Uid == 0
}

// ownerOnly rejects foreign owners and any group or other permission bit.
func ownerOnly(_ string, info os.FileInfo) (bool, error) {
	return trustedOwner(info) && info.Mode().Perm()&0o077 == 0, nil
}

// protectedFromOthers rejects foreign owners and group or other write; sticky root/owner ancestors only allow owners to replace entries.
func protectedFromOthers(_ string, info os.FileInfo, scope Scope) (bool, error) {
	if !trustedOwner(info) {
		return false, nil
	}
	// Without group or other write bits nobody else can change the path.
	if info.Mode().Perm()&0o022 == 0 {
		return true, nil
	}
	return scope == Ancestor && info.IsDir() && info.Mode()&os.ModeSticky != 0, nil
}

// executable requires at least one execute bit.
func executable(info os.FileInfo) bool {
	return info.Mode().Perm()&0o111 != 0
}
