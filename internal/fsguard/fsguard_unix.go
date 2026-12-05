//go:build !windows

package fsguard

import "os"

// restrictToOwner applies owner-only permission bits.
func restrictToOwner(path string, dir bool) error {
	// Directories need the search bit so the owner can still enter them.
	if dir {
		return os.Chmod(path, 0o700)
	}
	return os.Chmod(path, 0o600)
}

// ownerOnly rejects any group or other permission bit.
func ownerOnly(_ string, info os.FileInfo) (bool, error) {
	return info.Mode().Perm()&0o077 == 0, nil
}

// protectedFromOthers rejects group or other write; sticky ancestors only allow owners to replace entries.
func protectedFromOthers(_ string, info os.FileInfo, scope Scope) (bool, error) {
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
