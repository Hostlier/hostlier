package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hostlier/internal/packageexec"
)

// TestPackageUploadProgressFormatsTTYAndNonTTY verifies inline terminal updates and bounded non-TTY milestones.
func TestPackageUploadProgressFormatsTTYAndNonTTY(t *testing.T) {
	var nonTTY bytes.Buffer
	plain := &progressWriter{out: &nonTTY, tty: false, name: "postgres", total: 4 * 1024 * 1024}
	plain.start()
	plain.update(512 * 1024)
	plain.update(1024 * 1024)
	plain.update(2 * 1024 * 1024)
	plain.update(4 * 1024 * 1024)
	output := nonTTY.String()
	// Non-TTY output should include start and milestone percentages without spamming sub-25% chunks.
	for _, want := range []string{"Uploading postgres (4.0 MiB)...", "(25%)", "(50%)", "(100%)"} {
		// Each expected milestone must appear in the non-TTY transfer log.
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in non-TTY progress: %q", want, output)
		}
	}
	var ttyOut bytes.Buffer
	tty := &progressWriter{out: &ttyOut, tty: true, name: "postgres", total: 2048}
	tty.start()
	tty.update(1024)
	tty.update(2048)
	// TTY output should rewrite one inline line with carriage returns and finish with a newline.
	if !strings.Contains(ttyOut.String(), "\rUploading postgres: 1.0 KiB / 2.0 KiB (50%)") || !strings.HasSuffix(ttyOut.String(), "(100%)\033[K\n") {
		t.Fatalf("unexpected TTY progress output: %q", ttyOut.String())
	}
}

// TestRemotePackageInstallWritesProgressOnlyToStderr verifies stdout stays valid JSON while stderr reports each phase.
func TestRemotePackageInstallWritesProgressOnlyToStderr(t *testing.T) {
	source, data := cliGitFixture(t)
	remote, _ := packageRemoteFixture(t, data)
	var stdout, stderr bytes.Buffer
	err := RunWithOptions(context.Background(), []string{"package", "install", "postgres", "--repository", source, "--server", "production"}, strings.NewReader(""), &stdout, &stderr, Options{Home: t.TempDir(), Client: remote})
	// Installation must succeed while streaming status updates exclusively to stderr.
	if err != nil {
		t.Fatal(err)
	}
	var installed packageexec.Installation
	// Stdout must remain clean machine-readable JSON without interleaved progress text.
	if json.Unmarshal(stdout.Bytes(), &installed) != nil || installed.Name != "postgres" {
		t.Fatalf("stdout polluted by progress: %q", stdout.String())
	}
	progress := stderr.String()
	// Every major install phase must be visible on stderr.
	for _, want := range []string{"Checking platform on production...", "Downloading postgres (linux/arm64)", "Uploading postgres", "(100%)", "Activating postgres on production..."} {
		// Missing phase text would leave the user without visibility during slow network steps.
		if !strings.Contains(progress, want) {
			t.Fatalf("missing %q in stderr progress: %q", want, progress)
		}
	}
}
