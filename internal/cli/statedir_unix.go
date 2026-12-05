//go:build !windows

package cli

// defaultLocalStateDir is the administrator-controlled root for packages installed on this machine.
func defaultLocalStateDir() string {
	return "/var/lib/hostlier"
}
