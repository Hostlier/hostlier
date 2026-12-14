package recovery

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"hostlier/internal/model"
)

const (
	bundleV2Magic     = "HOSTLIER-S3-v2\x00"
	bundleV2ChunkSize = 4 << 20 // 4 MiB chunks
	bundleV2MaxMeta   = 1 << 20 // 1 MiB metadata cap
)

// BundleMeta carries authenticated backup metadata without holding native payload bytes in memory.
type BundleMeta struct {
	Version   int                    `json:"version"`
	ID        string                 `json:"id"`
	Source    string                 `json:"source"`
	CreatedAt int64                  `json:"createdAt"`
	Spec      model.ResourceSpec     `json:"spec"`
	Evidence  model.DatabaseEvidence `json:"evidence"`
	SHA256    string                 `json:"sha256"`
	Size      int64                  `json:"size"`
}

// SealStream encrypts a native backup stream of arbitrary size into the HOSTLIER-S3-PQ2
// post-quantum hybrid (ML-KEM-1024 + HKDF-SHA512 + AES-256-GCM) chunk-authenticated binary
// envelope with constant memory usage.
func SealStream(key []byte, meta BundleMeta, payload io.Reader, dst io.Writer) error {
	meta.Version = 2
	if !validBundleMeta(meta) {
		return errors.New("invalid backup metadata")
	}
	aead, kemCT, err := sealRecoveryDEK(key, "hostlier-s3-pq2")
	if err != nil {
		return err
	}
	metaPlain, err := json.Marshal(meta)
	if err != nil || len(metaPlain) > bundleV2MaxMeta {
		return errors.New("invalid backup metadata")
	}
	metaHash := sha256.Sum256(metaPlain)
	kemHash := sha256.Sum256(kemCT)

	baseNonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(baseNonce); err != nil {
		return err
	}

	bw := bufio.NewWriterSize(dst, 256*1024)
	if _, err = bw.WriteString(bundlePQ2Magic); err != nil {
		return err
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], bundleV2ChunkSize)
	if _, err = bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err = bw.Write(kemCT); err != nil {
		return err
	}
	if _, err = bw.Write(baseNonce); err != nil {
		return err
	}

	metaAAD := append([]byte("hostlier-s3-pq2-meta\x00"), kemHash[:]...)
	metaCipher := aead.Seal(nil, baseNonce, metaPlain, metaAAD)
	binary.BigEndian.PutUint32(hdr[:], uint32(len(metaCipher)))
	if _, err = bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err = bw.Write(metaCipher); err != nil {
		return err
	}

	hasher := sha256.New()
	buf := make([]byte, bundleV2ChunkSize)
	var total int64
	var chunkIdx uint64
	aad := make([]byte, 0, len("hostlier-s3-pq2-chunk")+64+9)
	aad = append(aad, "hostlier-s3-pq2-chunk"...)
	aad = append(aad, kemHash[:]...)
	aad = append(aad, metaHash[:]...)
	aad = append(aad, make([]byte, 9)...)
	idxOff := len(aad) - 9

	for {
		n, readErr := io.ReadFull(payload, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return readErr
		}
		isFinal := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
		if n > 0 {
			hasher.Write(buf[:n])
			total += int64(n)
		}
		nonce := deriveBundleNonce(baseNonce, chunkIdx+1)
		binary.BigEndian.PutUint64(aad[idxOff:idxOff+8], chunkIdx)
		if isFinal {
			aad[idxOff+8] = 1
		} else {
			aad[idxOff+8] = 0
		}
		cipherChunk := aead.Seal(nil, nonce, buf[:n], aad)
		binary.BigEndian.PutUint32(hdr[:], uint32(len(cipherChunk)))
		if _, err = bw.Write(hdr[:]); err != nil {
			return err
		}
		if _, err = bw.Write(cipherChunk); err != nil {
			return err
		}
		chunkIdx++
		if isFinal {
			break
		}
	}

	if total != meta.Size || hex.EncodeToString(hasher.Sum(nil)) != meta.SHA256 {
		return errors.New("backup payload digest mismatch during sealing")
	}
	return bw.Flush()
}

// OpenStream decrypts and authenticates HOSTLIER-S3-PQ2, HOSTLIER-S3-PQ1, legacy HOSTLIER-S3-v2,
// or legacy HOSTLIER-S3-v1 envelopes, writing plaintext payload bytes to dst.
func OpenStream(key []byte, src io.Reader, dst io.Writer) (BundleMeta, error) {
	if len(key) != 32 {
		return BundleMeta{}, errors.New("invalid recovery key")
	}
	br := bufio.NewReaderSize(src, 256*1024)
	if peekPQ, err := br.Peek(len(bundlePQ2Magic)); err == nil {
		if string(peekPQ) == bundlePQ2Magic {
			return openStreamPQ2(key, br, dst)
		}
		if string(peekPQ) == bundlePQ1Magic {
			return openStreamSingleFrame(key, br, dst)
		}
	}
	magic, err := br.Peek(len(bundleV2Magic))
	if err != nil {
		return BundleMeta{}, errors.New("invalid backup envelope")
	}
	if string(magic) == "HOSTLIER-S3-v1\x00" {
		return openStreamSingleFrame(key, br, dst)
	}
	if string(magic) != bundleV2Magic {
		return BundleMeta{}, errors.New("invalid backup envelope")
	}
	return openStreamV2(key, br, dst)
}

func openStreamSingleFrame(key []byte, br *bufio.Reader, dst io.Writer) (BundleMeta, error) {
	raw, readErr := io.ReadAll(io.LimitReader(br, MaxObject+1))
	if readErr != nil || len(raw) > MaxObject {
		return BundleMeta{}, errors.New("invalid backup envelope")
	}
	b, openErr := Open(key, raw)
	if openErr != nil {
		return BundleMeta{}, openErr
	}
	if dst != nil {
		if _, writeErr := dst.Write(b.Data); writeErr != nil {
			return BundleMeta{}, writeErr
		}
	}
	return BundleMeta{
		Version:   b.Version,
		ID:        b.ID,
		Source:    b.Source,
		CreatedAt: b.CreatedAt,
		Spec:      b.Spec,
		Evidence:  b.Evidence,
		SHA256:    b.SHA256,
		Size:      int64(len(b.Data)),
	}, nil
}

func openStreamPQ2(key []byte, br *bufio.Reader, dst io.Writer) (BundleMeta, error) {
	var meta BundleMeta
	if _, err := io.ReadFull(br, make([]byte, len(bundlePQ2Magic))); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	var hdr [4]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	chunkSize := binary.BigEndian.Uint32(hdr[:])
	if chunkSize == 0 || chunkSize > 64<<20 {
		return meta, errors.New("invalid backup chunk size")
	}
	kemCT := make([]byte, mlkem.CiphertextSize1024)
	if _, err := io.ReadFull(br, kemCT); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	aead, err := openRecoveryDEK(key, kemCT, "hostlier-s3-pq2")
	if err != nil {
		return meta, err
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err = io.ReadFull(br, baseNonce); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	if _, err = io.ReadFull(br, hdr[:]); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	metaCipherLen := int(binary.BigEndian.Uint32(hdr[:]))
	if metaCipherLen < aead.Overhead() || metaCipherLen > bundleV2MaxMeta+aead.Overhead() {
		return meta, errors.New("invalid backup metadata length")
	}
	metaCipher := make([]byte, metaCipherLen)
	if _, err = io.ReadFull(br, metaCipher); err != nil {
		return meta, errors.New("invalid backup metadata")
	}
	kemHash := sha256.Sum256(kemCT)
	metaAAD := append([]byte("hostlier-s3-pq2-meta\x00"), kemHash[:]...)
	metaPlain, err := aead.Open(nil, baseNonce, metaCipher, metaAAD)
	if err != nil {
		return meta, errors.New("backup authentication failed")
	}
	if json.Unmarshal(metaPlain, &meta) != nil || meta.Version != 2 || !validBundleMeta(meta) {
		return BundleMeta{}, errors.New("invalid backup content")
	}

	metaHash := sha256.Sum256(metaPlain)
	aad := make([]byte, 0, len("hostlier-s3-pq2-chunk")+64+9)
	aad = append(aad, "hostlier-s3-pq2-chunk"...)
	aad = append(aad, kemHash[:]...)
	aad = append(aad, metaHash[:]...)
	aad = append(aad, make([]byte, 9)...)
	idxOff := len(aad) - 9

	maxCipher := int(chunkSize) + aead.Overhead()
	cipherBuf := make([]byte, maxCipher)
	hasher := sha256.New()
	var total int64
	var chunkIdx uint64

	for {
		if _, err = io.ReadFull(br, hdr[:]); err != nil {
			return BundleMeta{}, errors.New("truncated backup stream")
		}
		cLen := int(binary.BigEndian.Uint32(hdr[:]))
		if cLen < aead.Overhead() || cLen > maxCipher {
			return BundleMeta{}, errors.New("invalid backup chunk length")
		}
		if _, err = io.ReadFull(br, cipherBuf[:cLen]); err != nil {
			return BundleMeta{}, errors.New("truncated backup chunk")
		}
		_, peekErr := br.Peek(1)
		isFinal := errors.Is(peekErr, io.EOF)
		nonce := deriveBundleNonce(baseNonce, chunkIdx+1)
		binary.BigEndian.PutUint64(aad[idxOff:idxOff+8], chunkIdx)
		if isFinal {
			aad[idxOff+8] = 1
		} else {
			aad[idxOff+8] = 0
		}
		plain, openErr := aead.Open(nil, nonce, cipherBuf[:cLen], aad)
		if openErr != nil {
			return BundleMeta{}, errors.New("backup authentication failed")
		}
		if len(plain) > 0 {
			hasher.Write(plain)
			total += int64(len(plain))
			if dst != nil {
				if _, writeErr := dst.Write(plain); writeErr != nil {
					return BundleMeta{}, writeErr
				}
			}
		}
		chunkIdx++
		if isFinal {
			break
		}
	}
	if total != meta.Size || hex.EncodeToString(hasher.Sum(nil)) != meta.SHA256 {
		return BundleMeta{}, errors.New("backup content digest mismatch")
	}
	return meta, nil
}

func openStreamV2(key []byte, br *bufio.Reader, dst io.Writer) (BundleMeta, error) {
	var meta BundleMeta
	if _, err := io.ReadFull(br, make([]byte, len(bundleV2Magic))); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return meta, errors.New("invalid recovery key")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return meta, err
	}
	var hdr [4]byte
	if _, err = io.ReadFull(br, hdr[:]); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	chunkSize := binary.BigEndian.Uint32(hdr[:])
	if chunkSize == 0 || chunkSize > 64<<20 {
		return meta, errors.New("invalid backup chunk size")
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err = io.ReadFull(br, baseNonce); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	if _, err = io.ReadFull(br, hdr[:]); err != nil {
		return meta, errors.New("invalid backup envelope")
	}
	metaCipherLen := int(binary.BigEndian.Uint32(hdr[:]))
	if metaCipherLen < aead.Overhead() || metaCipherLen > bundleV2MaxMeta+aead.Overhead() {
		return meta, errors.New("invalid backup metadata length")
	}
	metaCipher := make([]byte, metaCipherLen)
	if _, err = io.ReadFull(br, metaCipher); err != nil {
		return meta, errors.New("invalid backup metadata")
	}
	metaPlain, err := aead.Open(nil, baseNonce, metaCipher, []byte("hostlier-s3-v2-meta"))
	if err != nil {
		return meta, errors.New("backup authentication failed")
	}
	if json.Unmarshal(metaPlain, &meta) != nil || meta.Version != 2 || !validBundleMeta(meta) {
		return BundleMeta{}, errors.New("invalid backup content")
	}

	metaHash := sha256.Sum256(metaPlain)
	aad := make([]byte, 0, len("hostlier-s3-v2-chunk")+32+8+1)
	aad = append(aad, "hostlier-s3-v2-chunk"...)
	aad = append(aad, metaHash[:]...)
	aad = append(aad, make([]byte, 9)...)
	idxOff := len(aad) - 9

	maxCipher := int(chunkSize) + aead.Overhead()
	cipherBuf := make([]byte, maxCipher)
	hasher := sha256.New()
	var total int64
	var chunkIdx uint64

	for {
		if _, err = io.ReadFull(br, hdr[:]); err != nil {
			return BundleMeta{}, errors.New("truncated backup stream")
		}
		cLen := int(binary.BigEndian.Uint32(hdr[:]))
		if cLen < aead.Overhead() || cLen > maxCipher {
			return BundleMeta{}, errors.New("invalid backup chunk length")
		}
		if _, err = io.ReadFull(br, cipherBuf[:cLen]); err != nil {
			return BundleMeta{}, errors.New("truncated backup chunk")
		}
		_, peekErr := br.Peek(1)
		isFinal := errors.Is(peekErr, io.EOF)
		nonce := deriveBundleNonce(baseNonce, chunkIdx+1)
		binary.BigEndian.PutUint64(aad[idxOff:idxOff+8], chunkIdx)
		if isFinal {
			aad[idxOff+8] = 1
		} else {
			aad[idxOff+8] = 0
		}
		plain, openErr := aead.Open(nil, nonce, cipherBuf[:cLen], aad)
		if openErr != nil {
			return BundleMeta{}, errors.New("backup authentication failed")
		}
		if len(plain) > 0 {
			hasher.Write(plain)
			total += int64(len(plain))
			if dst != nil {
				if _, writeErr := dst.Write(plain); writeErr != nil {
					return BundleMeta{}, writeErr
				}
			}
		}
		chunkIdx++
		if isFinal {
			break
		}
	}
	if total != meta.Size || hex.EncodeToString(hasher.Sum(nil)) != meta.SHA256 {
		return BundleMeta{}, errors.New("backup content digest mismatch")
	}
	return meta, nil
}

func validBundleMeta(m BundleMeta) bool {
	validEngine := m.Spec.Type == "postgres" || m.Spec.Type == "redis" || m.Spec.Type == "neo4j"
	return validEngine && m.Source != "" && len(m.ID) == 64 && m.Size > 0 && len(m.SHA256) == 64 &&
		m.Spec.Type == m.Evidence.Engine && m.Evidence.Version != "" && len(m.Evidence.Digest) == 64
}

func deriveBundleNonce(base []byte, seq uint64) []byte {
	nonce := append([]byte(nil), base...)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], seq)
	off := len(nonce) - 8
	for i := 0; i < 8; i++ {
		nonce[off+i] ^= counter[i]
	}
	return nonce
}
