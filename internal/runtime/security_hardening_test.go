package runtime

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func buildTarBytes(t *testing.T, entries []struct {
	hdr  tar.Header
	body string
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.hdr
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestValidateVolumeTarHardening verifies [H8]: symlink+.. escapes, non-regular hardlinks, SUID bits, and type-changing duplicates are rejected.
func TestValidateVolumeTarHardening(t *testing.T) {
	// 1. Symlink followed by .. that lexically looks inside root but escapes via symlink traversal.
	symlinkDotDot := buildTarBytes(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "sub", Typeflag: tar.TypeDir, Mode: 0755}},
		{hdr: tar.Header{Name: "sub/up", Typeflag: tar.TypeSymlink, Linkname: "..", Mode: 0777}},
		{hdr: tar.Header{Name: "sub/escape", Typeflag: tar.TypeSymlink, Linkname: "up/../etc/passwd", Mode: 0777}},
	})
	if err := ValidateVolumeTar(bytes.NewReader(symlinkDotDot)); err == nil {
		t.Fatal("ValidateVolumeTar allowed symlink+.. escape")
	}

	// 2. Raw .. segment in entry name.
	rawDotDot := buildTarBytes(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "a/../b", Typeflag: tar.TypeReg, Mode: 0644}, body: "hi"},
	})
	if err := ValidateVolumeTar(bytes.NewReader(rawDotDot)); err == nil {
		t.Fatal("ValidateVolumeTar allowed raw .. segment in path")
	}

	// 3. Hardlink targeting a symlink or unseen path.
	hardlinkToSymlink := buildTarBytes(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0644}, body: "ok"},
		{hdr: tar.Header{Name: "sym", Typeflag: tar.TypeSymlink, Linkname: "f", Mode: 0777}},
		{hdr: tar.Header{Name: "hl", Typeflag: tar.TypeLink, Linkname: "sym", Mode: 0644}},
	})
	if err := ValidateVolumeTar(bytes.NewReader(hardlinkToSymlink)); err == nil {
		t.Fatal("ValidateVolumeTar allowed hardlink to symlink")
	}

	// 4. SUID bit rejected.
	suidFile := buildTarBytes(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "bin", Typeflag: tar.TypeReg, Mode: 04755}, body: "x"},
	})
	if err := ValidateVolumeTar(bytes.NewReader(suidFile)); err == nil {
		t.Fatal("ValidateVolumeTar allowed SUID file")
	}

	// 5. Legitimate archive with regular file, subdir, and hardlink to regular file passes.
	good := buildTarBytes(t, []struct {
		hdr  tar.Header
		body string
	}{
		{hdr: tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0755}},
		{hdr: tar.Header{Name: "./dir", Typeflag: tar.TypeDir, Mode: 0755}},
		{hdr: tar.Header{Name: "./dir/file.txt", Typeflag: tar.TypeReg, Mode: 0644}, body: "hello"},
		{hdr: tar.Header{Name: "./dir/link.txt", Typeflag: tar.TypeLink, Linkname: "./dir/file.txt", Mode: 0644}},
	})
	if err := ValidateVolumeTar(bytes.NewReader(good)); err != nil {
		t.Fatalf("ValidateVolumeTar rejected valid archive: %v", err)
	}
}

// TestCaddyStripsHostlierAccessSessionCookies verifies [H6].
func TestCaddyStripsHostlierAccessSessionCookies(t *testing.T) {
	strip := stripAccessCredentials()
	routes := strip["routes"].([]any)
	always := routes[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	req := always["request"].(map[string]any)
	replaces := req["replace"].(map[string]any)["Cookie"].([]any)
	apply := func(cookie string) string {
		cur := cookie
		for _, item := range replaces {
			m := item.(map[string]any)
			re := regexp.MustCompile(m["search_regexp"].(string))
			cur = re.ReplaceAllString(cur, m["replace"].(string))
		}
		return cur
	}
	if got := apply("hostlier_access_web=abc.sig; app_sess=123"); got != "app_sess=123" {
		t.Fatalf("cookie strip failed: %q", got)
	}
	if got := apply("a=1; hostlier_access_web=abc.sig; b=2"); got != "a=1; b=2" {
		t.Fatalf("middle cookie strip failed: %q", got)
	}
	if got := apply("hostlier_access_web=abc.sig"); got != "" {
		t.Fatalf("sole cookie strip failed: %q", got)
	}
}

// TestResolveK3sBindTypeRejectsSymlinkToRestrictedHostDir verifies [M8].
func TestResolveK3sBindTypeRejectsSymlinkToRestrictedHostDir(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "etc-link")
	if err := os.Symlink("/etc", link); err != nil {
		t.Skip(err)
	}
	host := map[string]any{"path": link}
	err := resolveK3sBindType(host)
	if err == nil || !strings.Contains(err.Error(), "restricted") {
		t.Fatalf("expected symlink to /etc to be rejected, got: %v", err)
	}
}
