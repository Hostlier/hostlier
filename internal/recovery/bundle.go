// Package recovery owns authenticated, portable database recovery bundles and S3 transport.
package recovery

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hostlier/internal/model"
)

const MaxPlain = 90 << 20
const MaxObject = MaxPlain + 4096

// Bundle authenticates native bytes together with engine, immutable image and restore evidence.
type Bundle struct {
	Version   int                    `json:"version"`
	ID        string                 `json:"id"`
	Source    string                 `json:"source"`
	CreatedAt int64                  `json:"createdAt"`
	Spec      model.ResourceSpec     `json:"spec"`
	Evidence  model.DatabaseEvidence `json:"evidence"`
	SHA256    string                 `json:"sha256"`
	Data      []byte                 `json:"data"`
}

// Digest binds bytes without disclosing database content in public receipts.
func Digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// Seal uses an independently supplied recovery key with hybrid ML-KEM-1024 + HKDF-SHA512 + AES-256-GCM;
// controller state alone cannot decrypt an offsite object.
func Seal(key []byte, b Bundle) ([]byte, error) {
	b.Version = 1
	b.SHA256 = Digest(b.Data)
	plain, err := json.Marshal(b)
	// Bound all allocations before encrypting a native snapshot.
	if err != nil || len(plain) > MaxPlain {
		return nil, errors.New("backup bundle too large")
	}
	aead, kemCT, err := sealRecoveryDEK(key, "hostlier-database-backup-pq1")
	// Only explicit 256-bit recovery keys are accepted.
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	_, err = rand.Read(nonce)
	// Nonce generation must succeed independently for every immutable object.
	if err != nil {
		return nil, err
	}
	kemHash := sha256.Sum256(kemCT)
	aad := append([]byte("hostlier-database-backup-pq1\x00"), kemHash[:]...)
	out := make([]byte, 0, len(bundlePQ1Magic)+len(kemCT)+len(nonce)+len(plain)+aead.Overhead())
	out = append(out, bundlePQ1Magic...)
	out = append(out, kemCT...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plain, aad), nil
}

// Open checks authenticated metadata and content (supporting both hybrid PQ1 and legacy v1 envelopes)
// before any imported backup becomes visible.
func Open(key, data []byte) (Bundle, error) {
	var b Bundle
	if len(data) > MaxObject {
		return b, errors.New("invalid backup envelope")
	}
	if len(data) >= len(bundlePQ1Magic)+mlkem.CiphertextSize1024+28 && string(data[:len(bundlePQ1Magic)]) == bundlePQ1Magic {
		off := len(bundlePQ1Magic)
		kemCT := data[off : off+mlkem.CiphertextSize1024]
		off += mlkem.CiphertextSize1024
		nonce := data[off : off+12]
		ct := data[off+12:]
		aead, err := openRecoveryDEK(key, kemCT, "hostlier-database-backup-pq1")
		if err != nil {
			return b, err
		}
		kemHash := sha256.Sum256(kemCT)
		aad := append([]byte("hostlier-database-backup-pq1\x00"), kemHash[:]...)
		plain, err := aead.Open(nil, nonce, ct, aad)
		if err != nil {
			return b, errors.New("backup authentication failed")
		}
		if !validBundle(plain, &b) {
			return Bundle{}, errors.New("invalid backup content")
		}
		return b, nil
	}
	prefix := []byte("HOSTLIER-S3-v1\x00")
	// Reject malformed objects before creating a decryptor.
	if len(data) < len(prefix)+28 || string(data[:len(prefix)]) != string(prefix) {
		return b, errors.New("invalid backup envelope")
	}
	block, err := aes.NewCipher(key)
	// Recovery requires the independently retained 256-bit key.
	if err != nil || len(key) != 32 {
		return b, errors.New("invalid recovery key")
	}
	aead, err := cipher.NewGCM(block)
	// Cryptographic initialization is mandatory.
	if err != nil {
		return b, err
	}
	plain, err := aead.Open(nil, data[len(prefix):len(prefix)+12], data[len(prefix)+12:], []byte("hostlier-database-backup-v1"))
	// Authentication failure never falls back to native import.
	if err != nil {
		return b, errors.New("backup authentication failed")
	}
	// Decode only a bounded, complete, supported bundle.
	if !validBundle(plain, &b) {
		return Bundle{}, errors.New("invalid backup content")
	}
	return b, nil
}

// validBundle checks authenticated metadata and native-byte integrity before any resource import.
func validBundle(plain []byte, b *Bundle) bool {
	if json.Unmarshal(plain, b) != nil || b.Version != 1 || len(b.Data) == 0 || len(b.Data) > 64<<20 || Digest(b.Data) != b.SHA256 {
		return false
	}
	return validBundleIdentity(*b)
}

// validBundleIdentity rejects unrelated or unsupported native engine evidence.
func validBundleIdentity(b Bundle) bool {
	validEngine := b.Spec.Type == "postgres" || b.Spec.Type == "redis" || b.Spec.Type == "neo4j"
	return validEngine && b.Source != "" && len(b.ID) == 64 && b.Spec.Type == b.Evidence.Engine && b.Evidence.Version != "" && len(b.Evidence.Digest) == 64
}
