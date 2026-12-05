package packageexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestExecutablePlatformRecognizesWindows cross-compiles tiny programs and checks their detected platform.
func TestExecutablePlatformRecognizesWindows(t *testing.T) {
	// The test needs the Go toolchain to produce real PE files.
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	// A minimal program is enough to exercise the PE headers.
	if err := os.WriteFile(source, []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Both supported Windows architectures map to the right platform.
	for _, arch := range []string{"amd64", "arm64"} {
		output := filepath.Join(dir, "p-"+arch+".exe")
		build := exec.Command("go", "build", "-o", output, source)
		build.Env = append(os.Environ(), "GOOS=windows", "GOARCH="+arch, "CGO_ENABLED=0", "GO111MODULE=off")
		// Report the compiler output when the build fails.
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", arch, err, out)
		}
		data, _ := os.ReadFile(output)
		got, err := ExecutablePlatform(data)
		// Each binary must be recognized as a native Windows executable.
		if err != nil || got != (Platform{OS: "windows", Arch: arch}) {
			t.Fatalf("%s: got %+v, %v", arch, got, err)
		}
	}
	// A DOS header alone is not a Windows executable.
	if _, err := ExecutablePlatform([]byte("MZ not really a program")); err == nil {
		t.Fatal("accepted a truncated MZ file")
	}
}
