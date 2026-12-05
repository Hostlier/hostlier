//go:build !windows

package packageexec

import "slices"

// stagedExecutablePattern names private package snapshots.
const stagedExecutablePattern = ".run-"

// isolatedEnvironment gives a package process a fixed locale and a private home directory.
func isolatedEnvironment(home string) []string {
	return []string{"LANG=C", "HOME=" + home}
}

// systemPath lists only the basic system tool directories shipped with the host.
func systemPath() string {
	return "/usr/local/bin:/usr/bin:/bin"
}

// reservedEnvironment reports whether a declared variable would replace an isolation setting.
func reservedEnvironment(key string) bool {
	return slices.Contains([]string{"HOME", "LANG", "PATH", "HOSTLIER_CLI"}, key)
}
