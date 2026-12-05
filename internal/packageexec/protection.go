package packageexec

import (
	"hostlier/internal/fsguard"
	"os"
)

// protected reports whether only trusted principals can modify path; unreadable permissions fail closed.
func protected(path string, info os.FileInfo, scope fsguard.Scope) bool {
	ok, err := fsguard.ProtectedFromOthers(path, info, scope)
	return err == nil && ok
}
