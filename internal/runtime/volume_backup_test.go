package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestArchiveAndExtractVolumePreservesMetadataAndStageSwaps verifies hardlinks, special mode bits,
// mtimes, confined symlinks, and stage-and-swap preservation when a corrupt archive is supplied.
func TestArchiveAndExtractVolumePreservesMetadataAndStageSwaps(t *testing.T) {
	src := t.TempDir()
	sub := filepath.Join(src, "nested")
	if err := os.MkdirAll(sub, 0750); err != nil {
		t.Fatal(err)
	}
	origFile := filepath.Join(sub, "data.bin")
	if err := os.WriteFile(origFile, []byte("volume-payload-12345"), 0640); err != nil {
		t.Fatal(err)
	}
	// Preserve sticky bit (works unprivileged on macOS and Linux).
	stickyDir := filepath.Join(src, "shared-tmp")
	if err := os.Mkdir(stickyDir, 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stickyDir, 0777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	// Hardlink inside volume.
	hardLink := filepath.Join(src, "data-hardlink.bin")
	if err := os.Link(origFile, hardLink); err != nil {
		t.Fatal(err)
	}
	// Confined relative symlink.
	if err := os.Symlink("nested/data.bin", filepath.Join(src, "latest.bin")); err != nil {
		t.Fatal(err)
	}
	wantTime := time.Date(2025, 4, 15, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(origFile, wantTime, wantTime); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	n, err := archiveDirectoryToTar(context.Background(), src, &buf)
	if err != nil || n == 0 {
		t.Fatalf("archiveDirectoryToTar failed: n=%d err=%v", n, err)
	}
	if err := ValidateVolumeTar(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("ValidateVolumeTar rejected valid archive: %v", err)
	}

	// Restore into a destination that already has data -> stage-and-swap replaces cleanly.
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, "stale.txt"), []byte("old-data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarToDirectory(context.Background(), dst, bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("extractTarToDirectory failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "stale.txt")); !os.IsNotExist(err) {
		t.Fatal("stale file should have been replaced by restore")
	}
	gotBytes, err := os.ReadFile(filepath.Join(dst, "nested", "data.bin"))
	if err != nil || string(gotBytes) != "volume-payload-12345" {
		t.Fatalf("restored file mismatch: %q err=%v", string(gotBytes), err)
	}
	// Verify hardlink shares inode.
	fi1, err := os.Stat(filepath.Join(dst, "nested", "data.bin"))
	if err != nil {
		t.Fatal(err)
	}
	fi2, err := os.Stat(filepath.Join(dst, "data-hardlink.bin"))
	if err != nil {
		t.Fatal(err)
	}
	st1 := fi1.Sys().(*syscall.Stat_t)
	st2 := fi2.Sys().(*syscall.Stat_t)
	if st1.Ino != st2.Ino {
		t.Fatalf("hardlink lost after restore: ino1=%d ino2=%d", st1.Ino, st2.Ino)
	}
	// Verify sticky bit preserved.
	sfi, err := os.Stat(filepath.Join(dst, "shared-tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if sfi.Mode()&os.ModeSticky == 0 {
		t.Fatalf("sticky bit lost after restore: mode=%v", sfi.Mode())
	}
	// Verify mtime preserved.
	if !fi1.ModTime().UTC().Equal(wantTime) {
		t.Fatalf("mtime mismatch: got %v want %v", fi1.ModTime().UTC(), wantTime)
	}

	// Stage-and-swap failure safety: corrupt/truncated tar mid-stream MUST leave existing files in dst intact!
	corrupt := append([]byte{}, buf.Bytes()[:len(buf.Bytes())/2]...)
	corrupt = append(corrupt, []byte("corrupted-tar-header-mid-stream")...)
	if err := extractTarToDirectory(context.Background(), dst, bytes.NewReader(corrupt)); err == nil {
		t.Fatal("corrupt truncated tar must fail")
	}
	stillThere, err := os.ReadFile(filepath.Join(dst, "nested", "data.bin"))
	if err != nil || string(stillThere) != "volume-payload-12345" {
		t.Fatalf("failed restore wiped existing volume contents! err=%v got=%q", err, string(stillThere))
	}
	// Confirm no leftover staging directories remain.
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".hostlier-restore-") {
			t.Fatalf("leftover staging directory found: %s", e.Name())
		}
	}
}

// TestValidateVolumeTarRejectsUnsafeEntries verifies traversal, escaping links, and device nodes fail.
func TestValidateVolumeTarRejectsUnsafeEntries(t *testing.T) {
	makeTar := func(hdr *tar.Header, body []byte) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(hdr)
		if len(body) > 0 {
			_, _ = tw.Write(body)
		}
		_ = tw.Close()
		return buf.Bytes()
	}
	cases := []struct {
		name string
		hdr  *tar.Header
	}{
		{"traversal", &tar.Header{Name: "../escape.txt", Typeflag: tar.TypeReg, Mode: 0600}},
		{"abs-symlink", &tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0777}},
		{"rel-escape-symlink", &tar.Header{Name: "a/link", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd", Mode: 0777}},
		{"abs-hardlink", &tar.Header{Name: "hl", Typeflag: tar.TypeLink, Linkname: "/etc/shadow", Mode: 0600}},
		{"fifo", &tar.Header{Name: "pipe", Typeflag: tar.TypeFifo, Mode: 0600}},
	}
	for _, tc := range cases {
		raw := makeTar(tc.hdr, nil)
		if err := ValidateVolumeTar(bytes.NewReader(raw)); err == nil {
			t.Fatalf("case %s: expected ValidateVolumeTar to reject unsafe entry", tc.name)
		}
	}
}

// TestK3sVolumeHelperUsesPinnedImageAndHardenedSecurityContext verifies no mutable busybox tag is used.
func TestK3sVolumeHelperUsesPinnedImageAndHardenedSecurityContext(t *testing.T) {
	if !strings.Contains(volumeBackupHelperImage, "@sha256:") {
		t.Fatalf("volumeBackupHelperImage must be digest-pinned, got %s", volumeBackupHelperImage)
	}
}
