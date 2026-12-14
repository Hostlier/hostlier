package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"strings"
)

const (
	pqRecordPrefix = "pq1:"
	pqPublicPrefix = "pqpub1:"

	pqSeedInfo      = "hostlier-store-mlkem1024-seed-v1"
	pqEncKeyInfo    = "hostlier-store-hybrid-enc-v1"
	pqBlobKeyInfo   = "hostlier-store-hybrid-blob-v1"
	pqRecordDEKInfo = "hostlier-store-record-pq1"
	pqPublicDEKInfo = "hostlier-store-pub-pq1"
	pqBlobDEKInfo   = "hostlier-store-blob-pq1"
	pqRecordAADTag  = "hostlier-store-record-pq1\x00"
	pqPublicAADTag  = "hostlier-store-pub-pq1\x00"
)

// initPostQuantumKeys derives domain-separated post-quantum (ML-KEM-1024) and
// hybrid symmetric subkeys from the 256-bit master key via HKDF-SHA512.
func initPostQuantumKeys(masterKey []byte) (*mlkem.DecapsulationKey1024, []byte, []byte, error) {
	seed, err := hkdf.Key(sha512.New, masterKey, nil, pqSeedInfo, mlkem.SeedSize)
	if err != nil {
		return nil, nil, nil, err
	}
	dk, err := mlkem.NewDecapsulationKey1024(seed)
	if err != nil {
		return nil, nil, nil, err
	}
	encKey, err := hkdf.Key(sha512.New, masterKey, nil, pqEncKeyInfo, 32)
	if err != nil {
		return nil, nil, nil, err
	}
	blobKey, err := hkdf.Key(sha512.New, masterKey, nil, pqBlobKeyInfo, 32)
	if err != nil {
		return nil, nil, nil, err
	}
	return dk, encKey, blobKey, nil
}

// EncapsulationKey returns the store's FIPS 203 ML-KEM-1024 public encapsulation key.
func (s *Store) EncapsulationKey() *mlkem.EncapsulationKey1024 {
	return s.pqKey.EncapsulationKey()
}

// deriveHybridDEK combines an ML-KEM-1024 shared secret with a domain-separated
// 256-bit symmetric subkey using HKDF-SHA512 to yield a per-object AES-256 key.
func deriveHybridDEK(sharedSecret, symKey, salt []byte, info string) ([]byte, error) {
	ikm := make([]byte, 0, len(sharedSecret)+len(symKey))
	ikm = append(ikm, sharedSecret...)
	ikm = append(ikm, symKey...)
	return hkdf.Key(sha512.New, ikm, salt, info, 32)
}

func newAES256GCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// EncryptWithAAD seals a secret using hybrid post-quantum ML-KEM-1024 + HKDF-SHA512 + AES-256-GCM,
// authenticating optional caller-supplied context AAD.
func (s *Store) EncryptWithAAD(value string, aad []byte) (string, error) {
	ss, kemCT := s.pqKey.EncapsulationKey().Encapsulate()
	dek, err := deriveHybridDEK(ss, s.encKey, kemCT[:32], pqRecordDEKInfo)
	if err != nil {
		return "", err
	}
	aead, err := newAES256GCM(dek)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	boundAAD := make([]byte, 0, len(pqRecordAADTag)+len(aad))
	boundAAD = append(boundAAD, pqRecordAADTag...)
	boundAAD = append(boundAAD, aad...)

	out := make([]byte, 0, len(kemCT)+len(nonce)+len(value)+aead.Overhead())
	out = append(out, kemCT...)
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, []byte(value), boundAAD)
	return pqRecordPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

// DecryptWithAAD decrypts and authenticates a hybrid ML-KEM-1024 record bound to aad.
// When aad is empty, legacy v1 AES-256-GCM records remain readable for backwards compatibility.
func (s *Store) DecryptWithAAD(value string, aad []byte) (string, error) {
	if encoded, ok := strings.CutPrefix(value, pqRecordPrefix); ok {
		raw, err := base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return "", errors.New("invalid post-quantum encrypted record")
		}
		const nonceSize = 12
		if len(raw) < mlkem.CiphertextSize1024+nonceSize+16 {
			return "", errors.New("invalid post-quantum encrypted record")
		}
		kemCT := raw[:mlkem.CiphertextSize1024]
		nonce := raw[mlkem.CiphertextSize1024 : mlkem.CiphertextSize1024+nonceSize]
		ct := raw[mlkem.CiphertextSize1024+nonceSize:]

		ss, err := s.pqKey.Decapsulate(kemCT)
		if err != nil {
			return "", errors.New("post-quantum decapsulation failed")
		}
		dek, err := deriveHybridDEK(ss, s.encKey, kemCT[:32], pqRecordDEKInfo)
		if err != nil {
			return "", err
		}
		aead, err := newAES256GCM(dek)
		if err != nil {
			return "", err
		}
		boundAAD := make([]byte, 0, len(pqRecordAADTag)+len(aad))
		boundAAD = append(boundAAD, pqRecordAADTag...)
		boundAAD = append(boundAAD, aad...)

		plain, err := aead.Open(nil, nonce, ct, boundAAD)
		if err != nil {
			return "", errors.New("post-quantum record authentication failed")
		}
		return string(plain), nil
	}
	if len(aad) > 0 {
		return "", errors.New("context-bound decryption requires a post-quantum envelope")
	}
	return s.decryptLegacy(value)
}

// EncryptForPublicKey seals data asymmetrically to an ML-KEM-1024 public encapsulation key
// without requiring possession of the store's decryption key.
func EncryptForPublicKey(ek *mlkem.EncapsulationKey1024, value string, aad []byte) (string, error) {
	if ek == nil {
		return "", errors.New("missing ML-KEM-1024 encapsulation key")
	}
	ss, kemCT := ek.Encapsulate()
	dek, err := hkdf.Key(sha512.New, ss, kemCT[:32], pqPublicDEKInfo, 32)
	if err != nil {
		return "", err
	}
	aead, err := newAES256GCM(dek)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	boundAAD := make([]byte, 0, len(pqPublicAADTag)+len(aad))
	boundAAD = append(boundAAD, pqPublicAADTag...)
	boundAAD = append(boundAAD, aad...)

	out := make([]byte, 0, len(kemCT)+len(nonce)+len(value)+aead.Overhead())
	out = append(out, kemCT...)
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, []byte(value), boundAAD)
	return pqPublicPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

// DecryptPublic decapsulates and authenticates a ciphertext produced by EncryptForPublicKey.
func (s *Store) DecryptPublic(value string, aad []byte) (string, error) {
	encoded, ok := strings.CutPrefix(value, pqPublicPrefix)
	if !ok {
		return "", errors.New("invalid public post-quantum envelope")
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("invalid public post-quantum envelope")
	}
	const nonceSize = 12
	if len(raw) < mlkem.CiphertextSize1024+nonceSize+16 {
		return "", errors.New("invalid public post-quantum envelope")
	}
	kemCT := raw[:mlkem.CiphertextSize1024]
	nonce := raw[mlkem.CiphertextSize1024 : mlkem.CiphertextSize1024+nonceSize]
	ct := raw[mlkem.CiphertextSize1024+nonceSize:]

	ss, err := s.pqKey.Decapsulate(kemCT)
	if err != nil {
		return "", errors.New("post-quantum decapsulation failed")
	}
	dek, err := hkdf.Key(sha512.New, ss, kemCT[:32], pqPublicDEKInfo, 32)
	if err != nil {
		return "", err
	}
	aead, err := newAES256GCM(dek)
	if err != nil {
		return "", err
	}
	boundAAD := make([]byte, 0, len(pqPublicAADTag)+len(aad))
	boundAAD = append(boundAAD, pqPublicAADTag...)
	boundAAD = append(boundAAD, aad...)

	plain, err := aead.Open(nil, nonce, ct, boundAAD)
	if err != nil {
		return "", errors.New("public post-quantum authentication failed")
	}
	return string(plain), nil
}
