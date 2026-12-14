package recovery

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/mlkem"
	"crypto/sha512"
	"errors"
)

const (
	bundlePQ1Magic     = "HOSTLIER-S3-PQ1\x00"
	bundlePQ2Magic     = "HOSTLIER-S3-PQ2\x00"
	ctrlBundlePQ1Magic = "HOSTLIER-CTRL-PQ1\x00"
	volBundlePQ1Magic  = "HOSTLIER-VOL-PQ1\x00"

	recoveryPQSeedInfo = "hostlier-recovery-mlkem1024-seed-v1"
	recoveryPQSymInfo  = "hostlier-recovery-hybrid-sym-v1"
)

// deriveRecoveryPQ derives a deterministic FIPS 203 ML-KEM-1024 decapsulation key
// and domain-separated 256-bit symmetric mixing key from the 32-byte recovery key via HKDF-SHA512.
func deriveRecoveryPQ(key []byte) (*mlkem.DecapsulationKey1024, []byte, error) {
	if len(key) != 32 {
		return nil, nil, errors.New("invalid recovery key")
	}
	seed, err := hkdf.Key(sha512.New, key, nil, recoveryPQSeedInfo, mlkem.SeedSize)
	if err != nil {
		return nil, nil, err
	}
	dk, err := mlkem.NewDecapsulationKey1024(seed)
	if err != nil {
		return nil, nil, err
	}
	symKey, err := hkdf.Key(sha512.New, key, nil, recoveryPQSymInfo, 32)
	if err != nil {
		return nil, nil, err
	}
	return dk, symKey, nil
}

// EncapsulationKey derives the ML-KEM-1024 public encapsulation key for a 32-byte recovery key.
func EncapsulationKey(key []byte) (*mlkem.EncapsulationKey1024, error) {
	dk, _, err := deriveRecoveryPQ(key)
	if err != nil {
		return nil, err
	}
	return dk.EncapsulationKey(), nil
}

// sealRecoveryDEK performs fresh ML-KEM-1024 encapsulation combined with the recovery
// symmetric subkey via HKDF-SHA512 to yield a per-object AES-256-GCM AEAD and KEM ciphertext.
func sealRecoveryDEK(key []byte, info string) (cipher.AEAD, []byte, error) {
	dk, symKey, err := deriveRecoveryPQ(key)
	if err != nil {
		return nil, nil, err
	}
	ss, kemCT := dk.EncapsulationKey().Encapsulate()
	aead, err := openRecoveryDEKWithSharedSecret(ss, symKey, kemCT, info)
	if err != nil {
		return nil, nil, err
	}
	return aead, kemCT, nil
}

// openRecoveryDEK decapsulates kemCT with the recovery ML-KEM-1024 key and derives the hybrid AES-256-GCM AEAD.
func openRecoveryDEK(key, kemCT []byte, info string) (cipher.AEAD, error) {
	dk, symKey, err := deriveRecoveryPQ(key)
	if err != nil {
		return nil, err
	}
	ss, err := dk.Decapsulate(kemCT)
	if err != nil {
		return nil, errors.New("backup authentication failed")
	}
	return openRecoveryDEKWithSharedSecret(ss, symKey, kemCT, info)
}

func openRecoveryDEKWithSharedSecret(ss, symKey, kemCT []byte, info string) (cipher.AEAD, error) {
	ikm := make([]byte, 0, len(ss)+len(symKey))
	ikm = append(ikm, ss...)
	ikm = append(ikm, symKey...)
	dek, err := hkdf.Key(sha512.New, ikm, kemCT[:32], info, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
