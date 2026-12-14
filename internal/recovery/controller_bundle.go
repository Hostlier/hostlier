package recovery

import (
	"bufio"
	"context"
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
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	ctrlBundleMagic = "HOSTLIER-CTRL-S3-v1\x00"
	volBundleMagic  = "HOSTLIER-VOL-S3-v1\x00"
)

// ControllerBundleMeta authenticates a portable offsite controller metadata snapshot.
type ControllerBundleMeta struct {
	Version        int    `json:"version"`
	ID             string `json:"id"`
	Hostname       string `json:"hostname"`
	StateDirectory string `json:"stateDirectory"`
	CreatedAt      int64  `json:"createdAt"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
}

// VolumeBundleMeta authenticates a portable offsite application volume snapshot.
type VolumeBundleMeta struct {
	Version          int    `json:"version"`
	ID               string `json:"id"`
	OwnerApplication string `json:"ownerApplication"`
	SwarmID          string `json:"swarmId,omitempty"`
	Volume           string `json:"volume"`
	CreatedAt        int64  `json:"createdAt"`
	SHA256           string `json:"sha256"`
	Size             int64  `json:"size"`
}

// TypedObjectInfo describes one discovered object under a partitioned recovery namespace.
type TypedObjectInfo struct {
	Key          string `json:"key"`
	LastModified int64  `json:"lastModified,omitempty"`
	Size         int64  `json:"size,omitempty"`
}

// TypedObjects extends S3 destinations with partitioned keyspaces for controller and volume archives.
type TypedObjects interface {
	PutTypedStream(ctx context.Context, namespace, ext, key string, body io.ReadSeeker, size int64) error
	GetTypedStream(ctx context.Context, namespace, ext, key string) (io.ReadCloser, error)
	DeleteTyped(ctx context.Context, namespace, ext, key string) error
	ListTyped(ctx context.Context, namespace, ext string) ([]string, error)
}

// TypedObjectLister optionally returns object timestamps and sizes alongside object IDs.
type TypedObjectLister interface {
	ListTypedInfo(ctx context.Context, namespace, ext string) ([]TypedObjectInfo, error)
}

func (s *S3) typedKey(namespace, ext, key string) (string, error) {
	if namespace != "controller" && namespace != "volumes" {
		return "", errors.New("invalid recovery namespace")
	}
	if ext != ".hcb" && ext != ".hvb" {
		return "", errors.New("invalid recovery extension")
	}
	if len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		return "", errors.New("invalid recovery object identity")
	}
	return s.Prefix + namespace + "/" + key + ext, nil
}

// PutTypedStream uploads an immutable controller or volume archive using multipart above 16 MiB.
func (s *S3) PutTypedStream(ctx context.Context, namespace, ext, key string, body io.ReadSeeker, size int64) error {
	path, err := s.typedKey(namespace, ext, key)
	if err != nil {
		return err
	}
	if size <= 0 {
		return errors.New("backup object is empty")
	}
	if size <= s3MultipartThreshold {
		_, err = s.Client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:        aws.String(s.Bucket),
			Key:           aws.String(path),
			Body:          body,
			ContentLength: aws.Int64(size),
			IfNoneMatch:   aws.String("*"),
			ContentType:   aws.String("application/octet-stream"),
		})
		return err
	}
	return s.putMultipart(ctx, path, body, size)
}

// GetTypedStream opens a streaming S3 download from a partitioned namespace.
func (s *S3) GetTypedStream(ctx context.Context, namespace, ext, key string) (io.ReadCloser, error) {
	path, err := s.typedKey(namespace, ext, key)
	if err != nil {
		return nil, err
	}
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(path),
	})
	if err != nil {
		return nil, err
	}
	return out.Body, nil
}

// DeleteTyped removes one verified controller or volume object under its partitioned prefix.
func (s *S3) DeleteTyped(ctx context.Context, namespace, ext, key string) error {
	path, err := s.typedKey(namespace, ext, key)
	if err != nil {
		return err
	}
	_, err = s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(path),
	})
	return err
}

// ListTyped discovers bounded object IDs under <prefix><namespace>/.
func (s *S3) ListTyped(ctx context.Context, namespace, ext string) ([]string, error) {
	items, err := s.ListTypedInfo(ctx, namespace, ext)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.Key)
	}
	return keys, nil
}

// ListTypedInfo discovers bounded objects and their S3 LastModified timestamps under <prefix><namespace>/.
func (s *S3) ListTypedInfo(ctx context.Context, namespace, ext string) ([]TypedObjectInfo, error) {
	if (namespace != "controller" && namespace != "volumes") || (ext != ".hcb" && ext != ".hvb") {
		return nil, errors.New("invalid recovery namespace")
	}
	subPrefix := s.Prefix + namespace + "/"
	pager := s3.NewListObjectsV2Paginator(s.Client, &s3.ListObjectsV2Input{
		Bucket:  aws.String(s.Bucket),
		Prefix:  aws.String(subPrefix),
		MaxKeys: aws.Int32(1000),
	})
	items := []TypedObjectInfo{}
	pages := 0
	for pager.HasMorePages() {
		pages++
		if pages > 10 {
			return nil, errors.New("recovery listing limit exceeded")
		}
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Contents {
			k := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(item.Key), subPrefix), ext)
			if path, err := s.typedKey(namespace, ext, k); err == nil && path == aws.ToString(item.Key) {
				var mod int64
				if item.LastModified != nil {
					mod = item.LastModified.UnixMilli()
				}
				items = append(items, TypedObjectInfo{
					Key:          k,
					LastModified: mod,
					Size:         aws.ToInt64(item.Size),
				})
			}
		}
		if len(items) > 10000 {
			return nil, errors.New("recovery listing limit exceeded")
		}
	}
	return items, nil
}

// PeekControllerMeta authenticates and reads only the encrypted header metadata of a
// HOSTLIER-CTRL-PQ1 or legacy HOSTLIER-CTRL-S3-v1 stream.
func PeekControllerMeta(key []byte, src io.Reader) (ControllerBundleMeta, error) {
	var meta ControllerBundleMeta
	metaPlain, err := peekChunkedHeader(key, ctrlBundlePQ1Magic, ctrlBundleMagic, "hostlier-ctrl-pq1", "hostlier-ctrl-s3-v1", src)
	if err != nil {
		return meta, err
	}
	if json.Unmarshal(metaPlain, &meta) != nil || meta.Version != 1 || len(meta.ID) != 64 || meta.StateDirectory == "" {
		return ControllerBundleMeta{}, errors.New("invalid controller backup metadata")
	}
	return meta, nil
}

func peekChunkedHeader(key []byte, pqMagic, legacyMagic, pqAAD, legacyAAD string, src io.Reader) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("invalid recovery key")
	}
	br := bufio.NewReaderSize(src, 4096)
	var aead cipher.AEAD
	var aad []byte
	var err error
	if peekPQ, pErr := br.Peek(len(pqMagic)); pErr == nil && string(peekPQ) == pqMagic {
		if _, err = io.ReadFull(br, make([]byte, len(pqMagic))); err != nil {
			return nil, errors.New("invalid backup envelope")
		}
		var hdr [4]byte
		if _, err = io.ReadFull(br, hdr[:]); err != nil {
			return nil, errors.New("invalid backup envelope")
		}
		chunkSize := binary.BigEndian.Uint32(hdr[:])
		if chunkSize == 0 || chunkSize > 64<<20 {
			return nil, errors.New("invalid backup chunk size")
		}
		kemCT := make([]byte, mlkem.CiphertextSize1024)
		if _, err = io.ReadFull(br, kemCT); err != nil {
			return nil, errors.New("invalid backup envelope")
		}
		aead, err = openRecoveryDEK(key, kemCT, pqAAD)
		if err != nil {
			return nil, err
		}
		kemHash := sha256.Sum256(kemCT)
		aad = append([]byte(pqAAD+"-meta\x00"), kemHash[:]...)
	} else {
		magicBuf := make([]byte, len(legacyMagic))
		if _, err = io.ReadFull(br, magicBuf); err != nil || string(magicBuf) != legacyMagic {
			return nil, errors.New("invalid backup envelope")
		}
		block, cErr := aes.NewCipher(key)
		if cErr != nil {
			return nil, errors.New("invalid recovery key")
		}
		aead, err = cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		var hdr [4]byte
		if _, err = io.ReadFull(br, hdr[:]); err != nil {
			return nil, errors.New("invalid backup envelope")
		}
		chunkSize := binary.BigEndian.Uint32(hdr[:])
		if chunkSize == 0 || chunkSize > 64<<20 {
			return nil, errors.New("invalid backup chunk size")
		}
		aad = []byte(legacyAAD + "-meta")
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err = io.ReadFull(br, baseNonce); err != nil {
		return nil, errors.New("invalid backup envelope")
	}
	var hdr [4]byte
	if _, err = io.ReadFull(br, hdr[:]); err != nil {
		return nil, errors.New("invalid backup envelope")
	}
	metaCipherLen := int(binary.BigEndian.Uint32(hdr[:]))
	if metaCipherLen < aead.Overhead() || metaCipherLen > bundleV2MaxMeta+aead.Overhead() {
		return nil, errors.New("invalid backup metadata length")
	}
	metaCipher := make([]byte, metaCipherLen)
	if _, err = io.ReadFull(br, metaCipher); err != nil {
		return nil, errors.New("invalid backup metadata")
	}
	metaPlain, err := aead.Open(nil, baseNonce, metaCipher, aad)
	if err != nil {
		return nil, errors.New("backup authentication failed")
	}
	return metaPlain, nil
}

// SealControllerStream encrypts a controller metadata archive into hybrid post-quantum HOSTLIER-CTRL-PQ1.
func SealControllerStream(key []byte, meta ControllerBundleMeta, payload io.Reader, dst io.Writer) error {
	meta.Version = 1
	if len(meta.ID) != 64 || meta.StateDirectory == "" || meta.Size <= 0 || len(meta.SHA256) != 64 {
		return errors.New("invalid controller backup metadata")
	}
	metaPlain, err := json.Marshal(meta)
	if err != nil || len(metaPlain) > bundleV2MaxMeta {
		return errors.New("invalid controller backup metadata")
	}
	return sealPQChunkedEnvelope(key, ctrlBundlePQ1Magic, "hostlier-ctrl-pq1", metaPlain, meta.Size, meta.SHA256, payload, dst)
}

// OpenControllerStream authenticates and decrypts a HOSTLIER-CTRL-PQ1 or legacy HOSTLIER-CTRL-S3-v1 archive.
func OpenControllerStream(key []byte, src io.Reader, dst io.Writer) (ControllerBundleMeta, error) {
	var meta ControllerBundleMeta
	metaPlain, total, digest, err := openChunkedEnvelope(key, ctrlBundlePQ1Magic, ctrlBundleMagic, "hostlier-ctrl-pq1", "hostlier-ctrl-s3-v1", src, dst)
	if err != nil {
		return meta, err
	}
	if json.Unmarshal(metaPlain, &meta) != nil || meta.Version != 1 || len(meta.ID) != 64 || meta.StateDirectory == "" || meta.Size != total || meta.SHA256 != digest {
		return ControllerBundleMeta{}, errors.New("invalid controller backup content")
	}
	return meta, nil
}

// SealVolumeStream encrypts an application volume archive into hybrid post-quantum HOSTLIER-VOL-PQ1.
func SealVolumeStream(key []byte, meta VolumeBundleMeta, payload io.Reader, dst io.Writer) error {
	meta.Version = 1
	if len(meta.ID) != 64 || meta.OwnerApplication == "" || meta.Volume == "" || meta.Size <= 0 || len(meta.SHA256) != 64 {
		return errors.New("invalid volume backup metadata")
	}
	metaPlain, err := json.Marshal(meta)
	if err != nil || len(metaPlain) > bundleV2MaxMeta {
		return errors.New("invalid volume backup metadata")
	}
	return sealPQChunkedEnvelope(key, volBundlePQ1Magic, "hostlier-vol-pq1", metaPlain, meta.Size, meta.SHA256, payload, dst)
}

// OpenVolumeStream authenticates and decrypts a HOSTLIER-VOL-PQ1 or legacy HOSTLIER-VOL-S3-v1 archive.
func OpenVolumeStream(key []byte, src io.Reader, dst io.Writer) (VolumeBundleMeta, error) {
	var meta VolumeBundleMeta
	metaPlain, total, digest, err := openChunkedEnvelope(key, volBundlePQ1Magic, volBundleMagic, "hostlier-vol-pq1", "hostlier-vol-s3-v1", src, dst)
	if err != nil {
		return meta, err
	}
	if json.Unmarshal(metaPlain, &meta) != nil || meta.Version != 1 || len(meta.ID) != 64 || meta.OwnerApplication == "" || meta.Volume == "" || meta.Size != total || meta.SHA256 != digest {
		return VolumeBundleMeta{}, errors.New("invalid volume backup content")
	}
	return meta, nil
}

func sealPQChunkedEnvelope(key []byte, magic, aadPrefix string, metaPlain []byte, wantSize int64, wantSHA string, payload io.Reader, dst io.Writer) error {
	aead, kemCT, err := sealRecoveryDEK(key, aadPrefix)
	if err != nil {
		return err
	}
	baseNonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(baseNonce); err != nil {
		return err
	}
	bw := bufio.NewWriterSize(dst, 256*1024)
	if _, err = bw.WriteString(magic); err != nil {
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
	kemHash := sha256.Sum256(kemCT)
	metaAAD := append([]byte(aadPrefix+"-meta\x00"), kemHash[:]...)
	metaCipher := aead.Seal(nil, baseNonce, metaPlain, metaAAD)
	binary.BigEndian.PutUint32(hdr[:], uint32(len(metaCipher)))
	if _, err = bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err = bw.Write(metaCipher); err != nil {
		return err
	}

	metaHash := sha256.Sum256(metaPlain)
	aad := make([]byte, 0, len(aadPrefix)+len("-chunk")+64+9)
	aad = append(aad, aadPrefix+"-chunk"...)
	aad = append(aad, kemHash[:]...)
	aad = append(aad, metaHash[:]...)
	aad = append(aad, make([]byte, 9)...)
	idxOff := len(aad) - 9

	buf := make([]byte, bundleV2ChunkSize)
	hasher := sha256.New()
	var total int64
	var chunkIdx uint64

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
	if total != wantSize || hex.EncodeToString(hasher.Sum(nil)) != wantSHA {
		return errors.New("backup payload digest mismatch during sealing")
	}
	return bw.Flush()
}

func openChunkedEnvelope(key []byte, pqMagic, legacyMagic, pqAAD, legacyAAD string, src io.Reader, dst io.Writer) ([]byte, int64, string, error) {
	if len(key) != 32 {
		return nil, 0, "", errors.New("invalid recovery key")
	}
	br := bufio.NewReaderSize(src, 256*1024)
	var aead cipher.AEAD
	var chunkSize uint32
	var metaAAD []byte
	var chunkAADBase []byte
	var err error
	var hdr [4]byte

	if peekPQ, pErr := br.Peek(len(pqMagic)); pErr == nil && string(peekPQ) == pqMagic {
		if _, err = io.ReadFull(br, make([]byte, len(pqMagic))); err != nil {
			return nil, 0, "", errors.New("invalid backup envelope")
		}
		if _, err = io.ReadFull(br, hdr[:]); err != nil {
			return nil, 0, "", errors.New("invalid backup envelope")
		}
		chunkSize = binary.BigEndian.Uint32(hdr[:])
		if chunkSize == 0 || chunkSize > 64<<20 {
			return nil, 0, "", errors.New("invalid backup chunk size")
		}
		kemCT := make([]byte, mlkem.CiphertextSize1024)
		if _, err = io.ReadFull(br, kemCT); err != nil {
			return nil, 0, "", errors.New("invalid backup envelope")
		}
		aead, err = openRecoveryDEK(key, kemCT, pqAAD)
		if err != nil {
			return nil, 0, "", err
		}
		kemHash := sha256.Sum256(kemCT)
		metaAAD = append([]byte(pqAAD+"-meta\x00"), kemHash[:]...)
		chunkAADBase = append([]byte(pqAAD+"-chunk"), kemHash[:]...)
	} else {
		magicBuf := make([]byte, len(legacyMagic))
		if _, err = io.ReadFull(br, magicBuf); err != nil || string(magicBuf) != legacyMagic {
			return nil, 0, "", errors.New("invalid backup envelope")
		}
		block, cErr := aes.NewCipher(key)
		if cErr != nil {
			return nil, 0, "", errors.New("invalid recovery key")
		}
		aead, err = cipher.NewGCM(block)
		if err != nil {
			return nil, 0, "", err
		}
		if _, err = io.ReadFull(br, hdr[:]); err != nil {
			return nil, 0, "", errors.New("invalid backup envelope")
		}
		chunkSize = binary.BigEndian.Uint32(hdr[:])
		if chunkSize == 0 || chunkSize > 64<<20 {
			return nil, 0, "", errors.New("invalid backup chunk size")
		}
		metaAAD = []byte(legacyAAD + "-meta")
		chunkAADBase = []byte(legacyAAD + "-chunk")
	}

	baseNonce := make([]byte, aead.NonceSize())
	if _, err = io.ReadFull(br, baseNonce); err != nil {
		return nil, 0, "", errors.New("invalid backup envelope")
	}
	if _, err = io.ReadFull(br, hdr[:]); err != nil {
		return nil, 0, "", errors.New("invalid backup envelope")
	}
	metaCipherLen := int(binary.BigEndian.Uint32(hdr[:]))
	if metaCipherLen < aead.Overhead() || metaCipherLen > bundleV2MaxMeta+aead.Overhead() {
		return nil, 0, "", errors.New("invalid backup metadata length")
	}
	metaCipher := make([]byte, metaCipherLen)
	if _, err = io.ReadFull(br, metaCipher); err != nil {
		return nil, 0, "", errors.New("invalid backup metadata")
	}
	metaPlain, err := aead.Open(nil, baseNonce, metaCipher, metaAAD)
	if err != nil {
		return nil, 0, "", errors.New("backup authentication failed")
	}

	metaHash := sha256.Sum256(metaPlain)
	aad := make([]byte, 0, len(chunkAADBase)+32+9)
	aad = append(aad, chunkAADBase...)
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
			return nil, 0, "", errors.New("truncated backup stream")
		}
		cLen := int(binary.BigEndian.Uint32(hdr[:]))
		if cLen < aead.Overhead() || cLen > maxCipher {
			return nil, 0, "", errors.New("invalid backup chunk length")
		}
		if _, err = io.ReadFull(br, cipherBuf[:cLen]); err != nil {
			return nil, 0, "", errors.New("truncated backup chunk")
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
			return nil, 0, "", errors.New("backup authentication failed")
		}
		if len(plain) > 0 {
			hasher.Write(plain)
			total += int64(len(plain))
			if dst != nil {
				if _, writeErr := dst.Write(plain); writeErr != nil {
					return nil, 0, "", writeErr
				}
			}
		}
		chunkIdx++
		if isFinal {
			break
		}
	}
	return metaPlain, total, hex.EncodeToString(hasher.Sum(nil)), nil
}
