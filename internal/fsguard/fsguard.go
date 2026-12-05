// Package fsguard answers "who else can touch this file?" the same way on every operating system.
// Unix answers come from permission bits; Windows answers come from the file's access-control list.
package fsguard

import "os"

// Scope selects which rights count as letting someone else interfere with a path.
type Scope int

const (
	// Contents covers a file or trusted directory whose bytes or entries must not change.
	Contents Scope = iota
	// Ancestor covers a parent directory, where others may add entries but must not replace existing ones.
	Ancestor
)

// RestrictToOwner limits an existing file or directory to its owner.
func RestrictToOwner(path string, dir bool) error {
	return restrictToOwner(path, dir)
}

// OwnerOnly reports whether nobody but the owner (and, on Windows, the system itself) can access path.
func OwnerOnly(path string, info os.FileInfo) (bool, error) {
	return ownerOnly(path, info)
}

// ProtectedFromOthers reports whether only trusted principals can modify path within scope.
func ProtectedFromOthers(path string, info os.FileInfo, scope Scope) (bool, error) {
	return protectedFromOthers(path, info, scope)
}

// Executable reports whether info can be launched as a program on this operating system.
func Executable(info os.FileInfo) bool {
	return executable(info)
}
