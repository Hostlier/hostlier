package recovery

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	s3MultipartThreshold = 16 << 20 // 16 MiB
	s3MultipartPartSize  = 8 << 20  // 8 MiB per part
)

// StreamingObjects extends Objects for multi-GB S3 uploads and downloads without
// buffering the full object in memory.
type StreamingObjects interface {
	PutStream(ctx context.Context, key string, body io.ReadSeeker, size int64) error
	GetStream(ctx context.Context, key string) (io.ReadCloser, error)
}

// PutStream uploads an immutable recovery object using single PutObject for small
// payloads and S3 multipart upload with conditional If-None-Match: * for larger payloads.
func (s *S3) PutStream(ctx context.Context, key string, body io.ReadSeeker, size int64) error {
	path, err := s.key(key)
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

func (s *S3) putMultipart(ctx context.Context, path string, body io.ReadSeeker, size int64) error {
	created, err := s.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:      aws.String(s.Bucket),
		Key:         aws.String(path),
		ContentType: aws.String("application/octet-stream"),
	})
	if err != nil {
		return err
	}
	uploadID := created.UploadId
	abort := func() {
		_, _ = s.Client.AbortMultipartUpload(context.Background(), &s3.AbortMultipartUploadInput{
			Bucket:   aws.String(s.Bucket),
			Key:      aws.String(path),
			UploadId: uploadID,
		})
	}

	var completed []types.CompletedPart
	var partNum int32 = 1
	buf := make([]byte, s3MultipartPartSize)
	var uploaded int64

	for uploaded < size {
		want := int64(len(buf))
		if rem := size - uploaded; rem < want {
			want = rem
		}
		n, readErr := io.ReadFull(body, buf[:want])
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			abort()
			return readErr
		}
		if n == 0 {
			break
		}
		out, upErr := s.Client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:        aws.String(s.Bucket),
			Key:           aws.String(path),
			UploadId:      uploadID,
			PartNumber:    aws.Int32(partNum),
			Body:          bytes.NewReader(buf[:n]),
			ContentLength: aws.Int64(int64(n)),
		})
		if upErr != nil {
			abort()
			return upErr
		}
		completed = append(completed, types.CompletedPart{
			ETag:       out.ETag,
			PartNumber: aws.Int32(partNum),
		})
		uploaded += int64(n)
		partNum++
	}
	if uploaded != size {
		abort()
		return errors.New("backup stream size mismatch during multipart upload")
	}
	_, err = s.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.Bucket),
		Key:             aws.String(path),
		UploadId:        uploadID,
		IfNoneMatch:     aws.String("*"),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		abort()
		return err
	}
	return nil
}

// GetStream opens a streaming S3 download without enforcing the legacy 90 MiB in-memory cap.
func (s *S3) GetStream(ctx context.Context, key string) (io.ReadCloser, error) {
	path, err := s.key(key)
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
