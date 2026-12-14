package recovery

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"hostlier/internal/model"
)

func TestPostQuantumRecoveryEnvelopesAndLegacyCompatibility(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)

	// 1. Single-frame Seal emits HOSTLIER-S3-PQ1 and opens cleanly.
	payload := []byte("pg-dump-post-quantum-payload")
	sealed, err := Seal(key, Bundle{
		ID:        strings.Repeat("1", 64),
		Source:    "pg-primary",
		CreatedAt: 1700000000000,
		Spec:      model.ResourceSpec{Name: "pg-primary", Type: "postgres", Storage: "10Gi"},
		Evidence:  model.DatabaseEvidence{Engine: "postgres", Version: "16.11", Digest: strings.Repeat("2", 64)},
		Data:      payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(sealed, []byte(bundlePQ1Magic)) {
		t.Fatalf("expected %q magic header", bundlePQ1Magic)
	}
	got, err := Open(key, sealed)
	if err != nil || !bytes.Equal(got.Data, payload) {
		t.Fatalf("Open PQ1 failed: err=%v", err)
	}
	// Flipping a byte inside the ML-KEM-1024 ciphertext must fail authentication.
	tampered := append([]byte(nil), sealed...)
	tampered[len(bundlePQ1Magic)+42] ^= 0x80
	if _, err := Open(key, tampered); err == nil {
		t.Fatal("expected tampered ML-KEM ciphertext to fail Open")
	}

	// 2. Legacy HOSTLIER-S3-v1 envelope remains readable by Open and OpenStream.
	b := Bundle{
		Version:   1,
		ID:        strings.Repeat("3", 64),
		Source:    "pg-legacy",
		CreatedAt: 1700000000000,
		Spec:      model.ResourceSpec{Name: "pg-legacy", Type: "postgres", Storage: "1Gi"},
		Evidence:  model.DatabaseEvidence{Engine: "postgres", Version: "16.11", Digest: strings.Repeat("4", 64)},
		SHA256:    Digest(payload),
		Data:      payload,
	}
	plain, _ := json.Marshal(b)
	blk, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(blk)
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	legacyV1 := gcm.Seal(append([]byte("HOSTLIER-S3-v1\x00"), nonce...), nonce, plain, []byte("hostlier-database-backup-v1"))
	if decoded, err := Open(key, legacyV1); err != nil || !bytes.Equal(decoded.Data, payload) {
		t.Fatalf("legacy v1 Open failed: err=%v", err)
	}

	// 3. Streaming controller & volume bundles emit PQ1 envelopes and support PeekControllerMeta.
	var ctrlBuf bytes.Buffer
	ctrlMeta := ControllerBundleMeta{
		ID:             strings.Repeat("a", 64),
		Hostname:       "hostlier.example.com",
		StateDirectory: "/var/lib/hostlier",
		CreatedAt:      1700000000000,
		SHA256:         Digest(payload),
		Size:           int64(len(payload)),
	}
	if err := SealControllerStream(key, ctrlMeta, bytes.NewReader(payload), &ctrlBuf); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(ctrlBuf.Bytes(), []byte(ctrlBundlePQ1Magic)) {
		t.Fatalf("expected %q magic header", ctrlBundlePQ1Magic)
	}
	peeked, err := PeekControllerMeta(key, bytes.NewReader(ctrlBuf.Bytes()))
	if err != nil || peeked.Hostname != ctrlMeta.Hostname {
		t.Fatalf("PeekControllerMeta PQ1 failed: meta=%+v err=%v", peeked, err)
	}
	var ctrlOut bytes.Buffer
	if _, err := OpenControllerStream(key, bytes.NewReader(ctrlBuf.Bytes()), &ctrlOut); err != nil || !bytes.Equal(ctrlOut.Bytes(), payload) {
		t.Fatalf("OpenControllerStream PQ1 failed: err=%v", err)
	}

	var volBuf bytes.Buffer
	volMeta := VolumeBundleMeta{
		ID:               strings.Repeat("b", 64),
		OwnerApplication: "web",
		Volume:           "uploads",
		CreatedAt:        1700000000000,
		SHA256:           Digest(payload),
		Size:             int64(len(payload)),
	}
	if err := SealVolumeStream(key, volMeta, bytes.NewReader(payload), &volBuf); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(volBuf.Bytes(), []byte(volBundlePQ1Magic)) {
		t.Fatalf("expected %q magic header", volBundlePQ1Magic)
	}
	var volOut bytes.Buffer
	if _, err := OpenVolumeStream(key, bytes.NewReader(volBuf.Bytes()), &volOut); err != nil || !bytes.Equal(volOut.Bytes(), payload) {
		t.Fatalf("OpenVolumeStream PQ1 failed: err=%v", err)
	}
	// Wrong key fails authentication.
	wrongKey := make([]byte, 32)
	_, _ = rand.Read(wrongKey)
	if _, err := OpenVolumeStream(wrongKey, bytes.NewReader(volBuf.Bytes()), io.Discard); err == nil {
		t.Fatal("expected wrong key to fail OpenVolumeStream")
	}
}
