package store

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostQuantumEncryptDecryptAndLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	state := map[string]string{}
	s, err := Open(dir, &state)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 1. Default Encrypt produces pq1: hybrid ML-KEM-1024 + AES-256-GCM envelope.
	enc, err := s.Encrypt("top-secret-db-password")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, pqRecordPrefix) {
		t.Fatalf("expected pq1: prefix, got %q", enc[:min(len(enc), 16)])
	}
	plain, err := s.Decrypt(enc)
	if err != nil || plain != "top-secret-db-password" {
		t.Fatalf("Decrypt failed: plain=%q err=%v", plain, err)
	}

	// 2. Context-bound AAD rejects ciphertext swapping across records.
	encA, err := s.EncryptWithAAD("secret-A", []byte("secret:alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.DecryptWithAAD(encA, []byte("secret:alpha")); err != nil || got != "secret-A" {
		t.Fatalf("DecryptWithAAD matching context failed: got=%q err=%v", got, err)
	}
	if _, err := s.DecryptWithAAD(encA, []byte("secret:beta")); err == nil {
		t.Fatal("expected AAD mismatch to fail authentication")
	}

	// 3. Asymmetric ML-KEM-1024 public encapsulation key roundtrip.
	ek := s.EncapsulationKey()
	pubSealed, err := EncryptForPublicKey(ek, "sealed-without-private-key", []byte("ctx"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pubSealed, pqPublicPrefix) {
		t.Fatalf("expected pqpub1: prefix")
	}
	if got, err := s.DecryptPublic(pubSealed, []byte("ctx")); err != nil || got != "sealed-without-private-key" {
		t.Fatalf("DecryptPublic failed: got=%q err=%v", got, err)
	}
	if _, err := s.DecryptPublic(pubSealed, []byte("wrong-ctx")); err == nil {
		t.Fatal("expected public AAD mismatch to fail")
	}

	// 4. Legacy v1 base64 AES-256-GCM ciphertexts remain transparently readable.
	nonce := make([]byte, s.aead.NonceSize())
	_, _ = rand.Read(nonce)
	legacyCT := base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte("legacy-v1-value"), nil))
	if got, err := s.Decrypt(legacyCT); err != nil || got != "legacy-v1-value" {
		t.Fatalf("legacy v1 Decrypt failed: got=%q err=%v", got, err)
	}
	// Context-bound DecryptWithAAD refuses legacy unauthenticated-context ciphertexts.
	if _, err := s.DecryptWithAAD(legacyCT, []byte("ctx")); err == nil {
		t.Fatal("expected legacy ciphertext without AAD to fail context-bound DecryptWithAAD")
	}

	// 5. PQ streaming blob chunk read and format magic check.
	payload := bytes.Repeat([]byte("post-quantum-stream-data-"), 4096)
	if _, err := s.EncryptStreamToBlob("pq.blob", bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	rawBlob, err := os.ReadFile(filepath.Join(dir, "pq.blob"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(rawBlob, []byte(blobStreamPQMagic)) {
		t.Fatalf("expected %q magic header on streaming blob", blobStreamPQMagic)
	}
	chunk, total, done, err := s.DecryptBlobChunk("pq.blob", 100, 250)
	if err != nil || total != int64(len(payload)) || done || !bytes.Equal(chunk, payload[100:350]) {
		t.Fatalf("DecryptBlobChunk mismatch: len=%d total=%d done=%v err=%v", len(chunk), total, done, err)
	}
}

func TestReadBundleRejectsDotDotEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.tar")
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "..", Mode: 0600, Size: 3, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("bad"))
	_ = tw.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBundle(path); err == nil {
		t.Fatal("expected literal '..' tar entry to be rejected")
	}
}
