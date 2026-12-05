//go:build !windows

package fsguard

import (
	"os"
	"path/filepath"
	"testing"
)

// TestUnixRulesMatchPermissionBits pins the helpers to the mode checks they replaced.
func TestUnixRulesMatchPermissionBits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	// Every case is checked against a fresh file with an exact mode.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		mode                os.FileMode
		ownerOnly, contents bool
		executable          bool
	}{
		{0o600, true, true, false},
		{0o700, true, true, true},
		{0o640, false, true, false},
		{0o755, false, true, true},
		{0o620, false, false, false},
		{0o602, false, false, false},
		{0o777, false, false, true},
	}
	// Compare each helper with the original bit expression for that mode.
	for _, c := range cases {
		// Chmod bypasses the umask, so the mode is exact.
		if err := os.Chmod(path, c.mode); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Lstat(path)
		owner, _ := OwnerOnly(path, info)
		contents, _ := ProtectedFromOthers(path, info, Contents)
		// Each mismatch names the mode that diverged.
		if owner != c.ownerOnly || contents != c.contents || Executable(info) != c.executable {
			t.Errorf("mode %o: ownerOnly=%v contents=%v executable=%v", c.mode, owner, contents, Executable(info))
		}
	}
}

// TestUnixStickyAncestor allows a world-writable sticky parent only in Ancestor scope.
func TestUnixStickyAncestor(t *testing.T) {
	dir := t.TempDir()
	// A sticky, world-writable directory mirrors /tmp.
	if err := os.Chmod(dir, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Lstat(dir)
	ancestor, _ := ProtectedFromOthers(dir, info, Ancestor)
	contents, _ := ProtectedFromOthers(dir, info, Contents)
	// Ancestors may be sticky; the installation directory itself may not.
	if !ancestor || contents {
		t.Fatalf("sticky: ancestor=%v contents=%v", ancestor, contents)
	}
}

// TestRestrictToOwner applies the same modes the callers used before.
func TestRestrictToOwner(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	// Start from broad modes so the restriction is observable.
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Both a file and a directory are restricted.
	if err := RestrictToOwner(file, false); err != nil {
		t.Fatal(err)
	}
	// The directory keeps its search bit.
	if err := RestrictToOwner(dir, true); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(file)
	di, _ := os.Stat(dir)
	// File becomes 0600 and directory 0700, as os.Chmod did before.
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("file %o dir %o", fi.Mode().Perm(), di.Mode().Perm())
	}
}
