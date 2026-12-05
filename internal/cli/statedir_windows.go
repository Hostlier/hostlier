//go:build windows

package cli

import (
	"os"
	"path/filepath"
)

// defaultLocalStateDir is the administrator-controlled root for packages installed on this machine.
func defaultLocalStateDir() string {
	root := os.Getenv("ProgramData")
	// A relative or missing value could place trusted packages inside a project.
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\ProgramData`
	}
	return filepath.Join(root, "Hostlier")
}
