package recovery

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"hostlier/internal/model"
)

type patternReader struct {
	remaining int64
	offset    int64
}

func (p *patternReader) Read(buf []byte) (int, error) {
	if p.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(buf)
	if int64(n) > p.remaining {
		n = int(p.remaining)
	}
	for i := 0; i < n; i++ {
		buf[i] = byte((p.offset + int64(i)*31) & 0xff)
	}
	p.offset += int64(n)
	p.remaining -= int64(n)
	return n, nil
}

// TestStreamBundleExceeds64MiB proves HOSTLIER-S3-v2 seals and opens backups larger
// than the legacy 64 MiB limit with chunk authentication and tamper rejection.
func TestStreamBundleExceeds64MiB(t *testing.T) {
	const payloadSize = int64(70 << 20) // 70 MiB > legacy 64 MiB cap
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	h := sha256.New()
	if _, err := io.Copy(h, &patternReader{remaining: payloadSize}); err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(h.Sum(nil))

	meta := BundleMeta{
		ID:        strings.Repeat("a", 64),
		Source:    "big-db",
		CreatedAt: 1700000000000,
		Spec:      model.ResourceSpec{Name: "big-db", Type: "postgres", Storage: "20Gi"},
		Evidence:  model.DatabaseEvidence{Engine: "postgres", Version: "16.11", Digest: strings.Repeat("b", 64)},
		SHA256:    digest,
		Size:      payloadSize,
	}

	var sealed bytes.Buffer
	if err := SealStream(key, meta, &patternReader{remaining: payloadSize}, &sealed); err != nil {
		t.Fatalf("SealStream failed for 70 MiB payload: %v", err)
	}

	outHash := sha256.New()
	gotMeta, err := OpenStream(key, bytes.NewReader(sealed.Bytes()), outHash)
	if err != nil {
		t.Fatalf("OpenStream failed for 70 MiB payload: %v", err)
	}
	if gotMeta.Size != payloadSize || gotMeta.SHA256 != digest || hex.EncodeToString(outHash.Sum(nil)) != digest {
		t.Fatalf("unexpected decoded metadata/digest: %+v", gotMeta)
	}

	// Tampering with a single byte in the middle of the stream must fail authentication.
	corrupted := append([]byte(nil), sealed.Bytes()...)
	corrupted[len(corrupted)/2] ^= 0x01
	if _, err := OpenStream(key, bytes.NewReader(corrupted), io.Discard); err == nil {
		t.Fatal("expected authentication failure on corrupted v2 stream")
	}

	// Truncating the final chunk must fail authentication (isFinal AAD binding).
	truncated := sealed.Bytes()[:len(sealed.Bytes())-64]
	if _, err := OpenStream(key, bytes.NewReader(truncated), io.Discard); err == nil {
		t.Fatal("expected failure on truncated v2 stream")
	}
}

// TestOpenStreamReadsLegacyV1 ensures existing HOSTLIER-S3-v1 objects stay readable.
func TestOpenStreamReadsLegacyV1(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	payload := []byte("legacy-v1-snapshot")
	sealed, err := Seal(key, Bundle{
		ID:        strings.Repeat("c", 64),
		Source:    "old-db",
		CreatedAt: 1700000000000,
		Spec:      model.ResourceSpec{Name: "old-db", Type: "postgres", Storage: "1Gi"},
		Evidence:  model.DatabaseEvidence{Engine: "postgres", Version: "16.11", Digest: strings.Repeat("d", 64)},
		Data:      payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	meta, err := OpenStream(key, bytes.NewReader(sealed), &out)
	if err != nil {
		t.Fatalf("OpenStream failed on legacy v1 bundle: %v", err)
	}
	if meta.Version != 1 || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("unexpected v1 result: meta=%+v payload=%q", meta, out.String())
	}
}
