package store

import (
	"bufio"
	"crypto/cipher"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const (
	blobStreamMagic     = "HOSTLIER-BLOB-v2\x00"
	blobStreamPQMagic   = "HOSTLIER-BLOB-PQ1\x00"
	blobStreamChunkSize = 4 << 20 // 4 MiB chunks
)

// EncryptStreamToBlob encrypts an arbitrarily large reader into a confined,
// post-quantum hybrid (ML-KEM-1024 + HKDF-SHA512 + AES-256-GCM) chunk-authenticated
// blob on disk with constant memory overhead.
func (s *Store) EncryptStreamToBlob(name string, src io.Reader) (int64, error) {
	if err := validBlobName(name); err != nil {
		return 0, err
	}
	target := filepath.Join(s.dir, name)
	temp := filepath.Join(s.dir, name+".tmp")
	if err := regularOrMissing(target); err != nil {
		return 0, err
	}
	if err := regularOrMissing(temp); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	cleanup := func(e error) (int64, error) {
		f.Close()
		_ = os.Remove(temp)
		return 0, e
	}
	if err = f.Chmod(0600); err != nil {
		return cleanup(err)
	}

	ss, kemCT := s.pqKey.EncapsulationKey().Encapsulate()
	dek, err := deriveHybridDEK(ss, s.blobKey, kemCT[:32], pqBlobDEKInfo)
	if err != nil {
		return cleanup(err)
	}
	aead, err := newAES256GCM(dek)
	if err != nil {
		return cleanup(err)
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(baseNonce); err != nil {
		return cleanup(err)
	}

	bw := bufio.NewWriterSize(f, 256*1024)
	if _, err = bw.WriteString(blobStreamPQMagic); err != nil {
		return cleanup(err)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], blobStreamChunkSize)
	if _, err = bw.Write(hdr[:]); err != nil {
		return cleanup(err)
	}
	if _, err = bw.Write(kemCT); err != nil {
		return cleanup(err)
	}
	if _, err = bw.Write(baseNonce); err != nil {
		return cleanup(err)
	}

	kemHash := sha256.Sum256(kemCT)
	aad := make([]byte, len(blobStreamPQMagic)+len(kemHash)+9)
	copy(aad, blobStreamPQMagic)
	copy(aad[len(blobStreamPQMagic):], kemHash[:])
	idxOff := len(blobStreamPQMagic) + len(kemHash)

	buf := make([]byte, blobStreamChunkSize)
	var total int64
	var chunkIdx uint64

	for {
		n, readErr := io.ReadFull(src, buf)
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return cleanup(readErr)
		}
		isFinal := errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)
		if n == 0 && total > 0 && isFinal {
			// Emit an empty final terminator chunk when input ended on an exact chunk boundary.
			if err = writeEncryptedBlobChunk(aead, bw, baseNonce, chunkIdx, true, nil, aad, idxOff); err != nil {
				return cleanup(err)
			}
			break
		}
		if err = writeEncryptedBlobChunk(aead, bw, baseNonce, chunkIdx, isFinal, buf[:n], aad, idxOff); err != nil {
			return cleanup(err)
		}
		total += int64(n)
		chunkIdx++
		if isFinal {
			break
		}
	}

	if err = bw.Flush(); err != nil {
		return cleanup(err)
	}
	if err = f.Sync(); err != nil {
		return cleanup(err)
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(temp)
		return 0, err
	}
	if err = os.Rename(temp, target); err != nil {
		_ = os.Remove(temp)
		return 0, err
	}
	return total, syncDirectory(s.dir)
}

func writeEncryptedBlobChunk(aead cipher.AEAD, w io.Writer, baseNonce []byte, idx uint64, isFinal bool, plain, aad []byte, idxOff int) error {
	nonce := deriveChunkNonce(baseNonce, idx)
	binary.BigEndian.PutUint64(aad[idxOff:idxOff+8], idx)
	if isFinal {
		aad[idxOff+8] = 1
	} else {
		aad[idxOff+8] = 0
	}
	cipherText := aead.Seal(nil, nonce, plain, aad)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(cipherText)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	_, err := w.Write(cipherText)
	return err
}

// DecryptBlobToWriter streams a decrypted blob (supporting PQ1 hybrid ML-KEM-1024 blobs,
// legacy v2 chunked blobs, and legacy single-frame blobs) directly into dst.
func (s *Store) DecryptBlobToWriter(name string, dst io.Writer) (int64, error) {
	if err := validBlobName(name); err != nil {
		return 0, err
	}
	path := filepath.Join(s.dir, name)
	if err := regularOrMissing(path); err != nil {
		return 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 256*1024)
	if peekPQ, peekErr := br.Peek(len(blobStreamPQMagic)); peekErr == nil && string(peekPQ) == blobStreamPQMagic {
		return s.decryptPQBlobToWriter(br, dst)
	}
	if peekV2, peekErr := br.Peek(len(blobStreamMagic)); peekErr == nil && string(peekV2) == blobStreamMagic {
		return s.decryptLegacyV2BlobToWriter(br, dst)
	}
	raw, readErr := io.ReadAll(br)
	if readErr != nil {
		return 0, readErr
	}
	plain, decErr := s.Decrypt(string(raw))
	if decErr != nil {
		return 0, decErr
	}
	n, writeErr := dst.Write([]byte(plain))
	return int64(n), writeErr
}

func (s *Store) decryptPQBlobToWriter(br *bufio.Reader, dst io.Writer) (int64, error) {
	if _, err := io.ReadFull(br, make([]byte, len(blobStreamPQMagic))); err != nil {
		return 0, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, errors.New("invalid encrypted blob header")
	}
	chunkSize := binary.BigEndian.Uint32(hdr[:])
	if chunkSize == 0 || chunkSize > 64<<20 {
		return 0, errors.New("invalid encrypted blob chunk size")
	}
	kemCT := make([]byte, mlkem.CiphertextSize1024)
	if _, err := io.ReadFull(br, kemCT); err != nil {
		return 0, errors.New("invalid post-quantum blob header")
	}
	ss, err := s.pqKey.Decapsulate(kemCT)
	if err != nil {
		return 0, errors.New("encrypted blob authentication failed")
	}
	dek, err := deriveHybridDEK(ss, s.blobKey, kemCT[:32], pqBlobDEKInfo)
	if err != nil {
		return 0, err
	}
	aead, err := newAES256GCM(dek)
	if err != nil {
		return 0, err
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(br, baseNonce); err != nil {
		return 0, errors.New("invalid encrypted blob nonce")
	}
	kemHash := sha256.Sum256(kemCT)
	aad := make([]byte, len(blobStreamPQMagic)+len(kemHash)+9)
	copy(aad, blobStreamPQMagic)
	copy(aad[len(blobStreamPQMagic):], kemHash[:])
	return streamDecryptChunks(aead, br, dst, chunkSize, baseNonce, aad, len(blobStreamPQMagic)+len(kemHash))
}

func (s *Store) decryptLegacyV2BlobToWriter(br *bufio.Reader, dst io.Writer) (int64, error) {
	if _, err := io.ReadFull(br, make([]byte, len(blobStreamMagic))); err != nil {
		return 0, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, errors.New("invalid encrypted blob header")
	}
	chunkSize := binary.BigEndian.Uint32(hdr[:])
	if chunkSize == 0 || chunkSize > 64<<20 {
		return 0, errors.New("invalid encrypted blob chunk size")
	}
	baseNonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(br, baseNonce); err != nil {
		return 0, errors.New("invalid encrypted blob nonce")
	}
	aad := make([]byte, 26)
	copy(aad[:17], blobStreamMagic)
	return streamDecryptChunks(s.aead, br, dst, chunkSize, baseNonce, aad, 17)
}

func streamDecryptChunks(aead cipher.AEAD, br *bufio.Reader, dst io.Writer, chunkSize uint32, baseNonce, aad []byte, idxOff int) (int64, error) {
	maxCipher := int(chunkSize) + aead.Overhead()
	cipherBuf := make([]byte, maxCipher)
	var total int64
	var chunkIdx uint64

	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
			return 0, errors.New("truncated encrypted blob")
		}
		cLen := int(binary.BigEndian.Uint32(lenBuf[:]))
		if cLen < aead.Overhead() || cLen > maxCipher {
			return 0, errors.New("invalid encrypted blob chunk length")
		}
		if _, err := io.ReadFull(br, cipherBuf[:cLen]); err != nil {
			return 0, errors.New("truncated encrypted blob chunk")
		}
		nonce := deriveChunkNonce(baseNonce, chunkIdx)
		binary.BigEndian.PutUint64(aad[idxOff:idxOff+8], chunkIdx)

		_, peekErr := br.Peek(1)
		isFinal := errors.Is(peekErr, io.EOF)
		if isFinal {
			aad[idxOff+8] = 1
		} else {
			aad[idxOff+8] = 0
		}
		plain, openErr := aead.Open(nil, nonce, cipherBuf[:cLen], aad)
		if openErr != nil {
			return 0, errors.New("encrypted blob authentication failed")
		}
		if len(plain) > 0 {
			nw, writeErr := dst.Write(plain)
			total += int64(nw)
			if writeErr != nil {
				return total, writeErr
			}
		}
		chunkIdx++
		if isFinal {
			return total, nil
		}
	}
}

func deriveChunkNonce(base []byte, idx uint64) []byte {
	nonce := append([]byte(nil), base...)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], idx)
	off := len(nonce) - 8
	for i := 0; i < 8; i++ {
		nonce[off+i] ^= counter[i]
	}
	return nonce
}

// DecryptBlobChunk reads and authenticates a bounded plaintext slice [offset, offset+limit)
// from a PQ1 chunked blob, legacy v2 chunked blob, or legacy single-frame blob without loading
// the entire blob into memory.
func (s *Store) DecryptBlobChunk(name string, offset, limit int64) (chunk []byte, total int64, done bool, err error) {
	if offset < 0 || limit <= 0 {
		return nil, 0, false, errors.New("invalid chunk range")
	}
	if err = validBlobName(name); err != nil {
		return nil, 0, false, err
	}
	path := filepath.Join(s.dir, name)
	if err = regularOrMissing(path); err != nil {
		return nil, 0, false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer f.Close()

	magicBuf := make([]byte, len(blobStreamPQMagic))
	n, _ := io.ReadFull(f, magicBuf)
	if n == len(blobStreamPQMagic) && string(magicBuf) == blobStreamPQMagic {
		return s.decryptPQBlobChunk(f, offset, limit)
	}
	if n >= len(blobStreamMagic) && string(magicBuf[:len(blobStreamMagic)]) == blobStreamMagic {
		if _, err = f.Seek(int64(len(blobStreamMagic)), io.SeekStart); err != nil {
			return nil, 0, false, err
		}
		return s.decryptLegacyV2BlobChunk(f, offset, limit)
	}

	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, false, err
	}
	raw, rErr := io.ReadAll(f)
	if rErr != nil {
		return nil, 0, false, rErr
	}
	plain, decErr := s.Decrypt(string(raw))
	if decErr != nil {
		return nil, 0, false, decErr
	}
	total = int64(len(plain))
	if offset >= total {
		return nil, total, true, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return []byte(plain[offset:end]), total, end >= total, nil
}

func (s *Store) decryptPQBlobChunk(f *os.File, offset, limit int64) ([]byte, int64, bool, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, 0, false, errors.New("invalid encrypted blob header")
	}
	chunkSize := int64(binary.BigEndian.Uint32(hdr[:]))
	if chunkSize <= 0 || chunkSize > 64<<20 {
		return nil, 0, false, errors.New("invalid encrypted blob chunk size")
	}
	kemCT := make([]byte, mlkem.CiphertextSize1024)
	if _, err := io.ReadFull(f, kemCT); err != nil {
		return nil, 0, false, errors.New("invalid post-quantum blob header")
	}
	ss, err := s.pqKey.Decapsulate(kemCT)
	if err != nil {
		return nil, 0, false, errors.New("encrypted blob authentication failed")
	}
	dek, err := deriveHybridDEK(ss, s.blobKey, kemCT[:32], pqBlobDEKInfo)
	if err != nil {
		return nil, 0, false, err
	}
	aead, err := newAES256GCM(dek)
	if err != nil {
		return nil, 0, false, err
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(f, baseNonce); err != nil {
		return nil, 0, false, errors.New("invalid encrypted blob nonce")
	}
	kemHash := sha256.Sum256(kemCT)
	aad := make([]byte, len(blobStreamPQMagic)+len(kemHash)+9)
	copy(aad, blobStreamPQMagic)
	copy(aad[len(blobStreamPQMagic):], kemHash[:])
	return seekDecryptChunks(aead, f, chunkSize, baseNonce, aad, len(blobStreamPQMagic)+len(kemHash), offset, limit)
}

func (s *Store) decryptLegacyV2BlobChunk(f *os.File, offset, limit int64) ([]byte, int64, bool, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, 0, false, errors.New("invalid encrypted blob header")
	}
	chunkSize := int64(binary.BigEndian.Uint32(hdr[:]))
	if chunkSize <= 0 || chunkSize > 64<<20 {
		return nil, 0, false, errors.New("invalid encrypted blob chunk size")
	}
	baseNonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(f, baseNonce); err != nil {
		return nil, 0, false, errors.New("invalid encrypted blob nonce")
	}
	aad := make([]byte, 26)
	copy(aad[:17], blobStreamMagic)
	return seekDecryptChunks(s.aead, f, chunkSize, baseNonce, aad, 17, offset, limit)
}

func seekDecryptChunks(aead cipher.AEAD, f *os.File, chunkSize int64, baseNonce, aad []byte, idxOff int, offset, limit int64) ([]byte, int64, bool, error) {
	overhead := int64(aead.Overhead())
	maxCipher := chunkSize + overhead
	fileInfo, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	fileSize := fileInfo.Size()

	var hdr [4]byte
	var plainPos int64
	var chunkIdx uint64
	var out []byte
	endTarget := offset + limit

	for {
		curFileOff, _ := f.Seek(0, io.SeekCurrent)
		if curFileOff >= fileSize {
			break
		}
		if _, err = io.ReadFull(f, hdr[:]); err != nil {
			return nil, 0, false, errors.New("truncated encrypted blob")
		}
		cLen := int64(binary.BigEndian.Uint32(hdr[:]))
		if cLen < overhead || cLen > maxCipher {
			return nil, 0, false, errors.New("invalid encrypted blob chunk length")
		}
		pLen := cLen - overhead
		nextFileOff := curFileOff + 4 + cLen
		if nextFileOff > fileSize {
			return nil, 0, false, errors.New("truncated encrypted blob chunk")
		}
		isFinal := nextFileOff == fileSize
		chunkStart := plainPos
		chunkEnd := plainPos + pLen

		needDecrypt := (chunkEnd > offset && chunkStart < endTarget && pLen > 0) || (isFinal && pLen == 0)
		if needDecrypt {
			cipherBuf := make([]byte, cLen)
			if _, err = io.ReadFull(f, cipherBuf); err != nil {
				return nil, 0, false, errors.New("truncated encrypted blob chunk")
			}
			nonce := deriveChunkNonce(baseNonce, chunkIdx)
			binary.BigEndian.PutUint64(aad[idxOff:idxOff+8], chunkIdx)
			if isFinal {
				aad[idxOff+8] = 1
			} else {
				aad[idxOff+8] = 0
			}
			plain, openErr := aead.Open(nil, nonce, cipherBuf, aad)
			if openErr != nil {
				return nil, 0, false, errors.New("encrypted blob authentication failed")
			}
			if pLen > 0 && chunkEnd > offset && chunkStart < endTarget {
				sliceStart := int64(0)
				if offset > chunkStart {
					sliceStart = offset - chunkStart
				}
				sliceEnd := pLen
				if endTarget < chunkEnd {
					sliceEnd = endTarget - chunkStart
				}
				out = append(out, plain[sliceStart:sliceEnd]...)
			}
		} else {
			if _, err = f.Seek(cLen, io.SeekCurrent); err != nil {
				return nil, 0, false, err
			}
		}

		plainPos = chunkEnd
		chunkIdx++
		if isFinal {
			break
		}
	}
	total := plainPos
	done := offset+int64(len(out)) >= total
	return out, total, done, nil
}
