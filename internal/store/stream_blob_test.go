package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type streamFillReader struct {
	remaining int64
	pos       int64
}

func (r *streamFillReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := 0; i < n; i++ {
		p[i] = byte((r.pos + int64(i)*17) & 0xff)
	}
	r.pos += int64(n)
	r.remaining -= int64(n)
	return n, nil
}

// TestStreamBlobExceeds64MiBAndLegacyCompatibility verifies unbounded chunk-authenticated
// local backup blobs and backwards-compatible decryption of legacy single-frame blobs.
func TestStreamBlobExceeds64MiBAndLegacyCompatibility(t *testing.T) {
	dir := t.TempDir()
	state := map[string]any{}
	s, err := Open(dir, &state)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const size = int64(68 << 20) // 68 MiB > legacy 64 MiB limit
	wantHash := sha256.New()
	if _, err = io.Copy(wantHash, &streamFillReader{remaining: size}); err != nil {
		t.Fatal(err)
	}
	wantHex := hex.EncodeToString(wantHash.Sum(nil))

	written, err := s.EncryptStreamToBlob("large.backup", &streamFillReader{remaining: size})
	if err != nil || written != size {
		t.Fatalf("EncryptStreamToBlob failed: written=%d err=%v", written, err)
	}
	gotHash := sha256.New()
	readBack, err := s.DecryptBlobToWriter("large.backup", gotHash)
	if err != nil || readBack != size || hex.EncodeToString(gotHash.Sum(nil)) != wantHex {
		t.Fatalf("DecryptBlobToWriter mismatch: readBack=%d err=%v", readBack, err)
	}

	// Verify tamper detection on chunked blob.
	blobPath := filepath.Join(dir, "large.backup")
	f, err := os.OpenFile(blobPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	_, _ = f.ReadAt(b[:], 512)
	b[0] ^= 0xff
	_, _ = f.WriteAt(b[:], 512)
	f.Close()
	if _, err = s.DecryptBlobToWriter("large.backup", io.Discard); err == nil {
		t.Fatal("expected tampered chunked blob to fail authentication")
	}

	// Verify legacy single-frame encrypted blobs still decrypt seamlessly.
	legacy, err := s.Encrypt("legacy-backup-bytes")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.WriteBlob("old.backup", []byte(legacy)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err = s.DecryptBlobToWriter("old.backup", &out); err != nil || out.String() != "legacy-backup-bytes" {
		t.Fatalf("legacy blob decrypt failed: out=%q err=%v", out.String(), err)
	}
}
