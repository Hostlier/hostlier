//go:build windows

package packageexec

import (
	"os"
	"path/filepath"
	"strings"
)

// stagedExecutablePattern ends in .exe because CreateProcess only launches files it recognises by extension.
const stagedExecutablePattern = ".run-*.exe"

// isolatedEnvironment gives a package process a fixed locale, a private profile and the variables
// Windows programs need to start (SystemRoot for system DLLs and crypto, TEMP for scratch files).
func isolatedEnvironment(home string) []string {
	root := systemRoot()
	temp := os.TempDir()
	return []string{
		"LANG=C",
		"HOME=" + home,
		"USERPROFILE=" + home,
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"TEMP=" + temp,
		"TMP=" + temp,
		"SystemRoot=" + root,
		"SystemDrive=" + filepath.VolumeName(root),
		"ComSpec=" + filepath.Join(root, "System32", "cmd.exe"),
		"PATHEXT=.COM;.EXE;.BAT;.CMD",
	}
}

// systemPath lists only the Windows system directories.
func systemPath() string {
	root := systemRoot()
	return strings.Join([]string{filepath.Join(root, "System32"), root, filepath.Join(root, "System32", "Wbem")}, string(os.PathListSeparator))
}

// systemRoot returns the Windows directory, ignoring relative or missing values.
func systemRoot() string {
	root := os.Getenv("SystemRoot")
	// A relative or empty value could point package lookups into the project.
	if root == "" || !filepath.IsAbs(root) {
		return `C:\Windows`
	}
	return root
}

// reservedEnvironment reports whether a declared variable would replace an isolation setting.
// Windows variable names ignore case, so the comparison does too.
func reservedEnvironment(key string) bool {
	reserved := []string{"PATH", "HOSTLIER_CLI"}
	// Every variable set by isolatedEnvironment is part of the sandbox.
	for _, entry := range isolatedEnvironment("") {
		// Only the variable name matters.
		name, _, _ := strings.Cut(entry, "=")
		reserved = append(reserved, name)
	}
	// Any spelling of a reserved name is rejected.
	for _, name := range reserved {
		// Case-insensitive match, as Windows resolves variables.
		if strings.EqualFold(name, key) {
			return true
		}
	}
	return false
}
