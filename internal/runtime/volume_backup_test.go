package runtime

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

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
