package githubpackages

import (
	"hostlier/internal/packageexec"
	"testing"
)

// TestCatalogIdentityWindowsExtension accepts .exe only for Windows assets.
func TestCatalogIdentityWindowsExtension(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
		want packageexec.Platform
	}{
		{"hostlier-my-tool-windows-amd64.exe", true, packageexec.Platform{OS: "windows", Arch: "amd64"}},
		{"hostlier-my-tool-windows-arm64.exe", true, packageexec.Platform{OS: "windows", Arch: "arm64"}},
		{"hostlier-my-tool-windows-amd64", false, packageexec.Platform{}},
		{"hostlier-my-tool-linux-amd64.exe", false, packageexec.Platform{}},
		{"hostlier-my-tool-linux-amd64", true, packageexec.Platform{OS: "linux", Arch: "amd64"}},
	}
	// Each asset name is classified exactly as the installer would look it up.
	for _, c := range cases {
		name, target, ok := catalogIdentity(asset{ID: 1, Size: 1, Name: c.name})
		// Accepted names must also yield the right package name and platform.
		if ok != c.ok || (ok && (name != "my-tool" || target != c.want)) {
			t.Errorf("%s: got %q %+v %v", c.name, name, target, ok)
		}
	}
}
