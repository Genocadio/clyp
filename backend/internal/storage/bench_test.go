// Package storage_test benchmarks the object storage backends so the
// filesystem and S3 paths can be compared with numbers.
//
// Run the filesystem numbers with:
//
//	go test -run '^$' -bench . -benchtime 3x ./internal/storage/
//
// The S3 numbers need a reachable MinIO or S3 endpoint:
//
//	CLYP_TEST_S3_ENDPOINT=http://127.0.0.1:9000 \
//	CLYP_TEST_S3_ACCESS_KEY=... CLYP_TEST_S3_SECRET_KEY=... \
//	go test -run '^$' -bench . -benchtime 3x ./internal/storage/
package storage_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/storage/filesystem"
	"clyp.app/backend/internal/storage/s3"
)

const (
	benchSize  = 64 << 20
	benchChunk = 16 << 20
)

// BenchmarkUpload measures writing a 64 MiB object as 16 MiB chunks.
func BenchmarkUpload(b *testing.B) {
	b.Run("filesystem", func(b *testing.B) {
		runUpload(b, openFilesystem(b))
	})
	b.Run("s3", func(b *testing.B) {
		runUpload(b, openS3(b))
	})
}

// BenchmarkFinalize measures committing a fully uploaded 64 MiB object.
func BenchmarkFinalize(b *testing.B) {
	b.Run("filesystem", func(b *testing.B) {
		runFinalize(b, openFilesystem(b))
	})
	b.Run("s3", func(b *testing.B) {
		runFinalize(b, openS3(b))
	})
}

// BenchmarkDownload measures reading a 64 MiB object from start to end.
func BenchmarkDownload(b *testing.B) {
	b.Run("filesystem", func(b *testing.B) {
		runDownload(b, openFilesystem(b))
	})
	b.Run("s3", func(b *testing.B) {
		runDownload(b, openS3(b))
	})
}

func runUpload(b *testing.B, backend storage.ObjectStorage) {
	ctx := context.Background()
	body := benchBody()
	b.SetBytes(benchSize)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		handle, err := backend.BeginUpload(ctx, benchKey("upload", i), storage.UploadOptions{
			Size:        benchSize,
			ContentType: "application/octet-stream",
		})
		if err != nil {
			b.Fatalf("BeginUpload() error = %v", err)
		}
		for offset := int64(0); offset < benchSize; offset += benchChunk {
			length := int64(benchChunk)
			if offset+length > benchSize {
				length = benchSize - offset
			}
			handle, err = backend.WriteChunk(ctx, handle, offset, bytes.NewReader(body[offset:offset+length]), length)
			if err != nil {
				b.Fatalf("WriteChunk(offset %d) error = %v", offset, err)
			}
		}
		b.StopTimer()
		if err := backend.AbortUpload(ctx, handle); err != nil {
			b.Fatalf("AbortUpload() error = %v", err)
		}
		b.StartTimer()
	}
}

func runFinalize(b *testing.B, backend storage.ObjectStorage) {
	ctx := context.Background()
	body := benchBody()
	b.SetBytes(benchSize)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		handle := prepareUpload(b, backend, body, benchKey("finalize", i))
		b.StartTimer()
		info, err := backend.CompleteUpload(ctx, handle)
		if err != nil {
			b.Fatalf("CompleteUpload() error = %v", err)
		}
		b.StopTimer()
		if err := backend.Delete(ctx, info.Key); err != nil {
			b.Fatalf("Delete() error = %v", err)
		}
		b.StartTimer()
	}
}

func runDownload(b *testing.B, backend storage.ObjectStorage) {
	ctx := context.Background()
	body := benchBody()
	key := benchKey("download", 0)
	handle := prepareUpload(b, backend, body, key)
	if _, err := backend.CompleteUpload(ctx, handle); err != nil {
		b.Fatalf("CompleteUpload() error = %v", err)
	}
	b.Cleanup(func() {
		if err := backend.Delete(context.Background(), key); err != nil {
			b.Errorf("Delete() error = %v", err)
		}
	})

	b.SetBytes(benchSize)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reader, err := backend.Get(ctx, key)
		if err != nil {
			b.Fatalf("Get() error = %v", err)
		}
		written, copyErr := io.Copy(io.Discard, reader)
		closeErr := reader.Close()
		if copyErr != nil || closeErr != nil {
			b.Fatalf("read object: %v", copyErr)
		}
		if written != benchSize {
			b.Fatalf("read %d bytes, want %d", written, benchSize)
		}
	}
}

func prepareUpload(b *testing.B, backend storage.ObjectStorage, body []byte, key string) storage.UploadHandle {
	b.Helper()
	ctx := context.Background()
	handle, err := backend.BeginUpload(ctx, key, storage.UploadOptions{
		Size:        benchSize,
		ContentType: "application/octet-stream",
	})
	if err != nil {
		b.Fatalf("BeginUpload() error = %v", err)
	}
	for offset := int64(0); offset < benchSize; offset += benchChunk {
		length := int64(benchChunk)
		if offset+length > benchSize {
			length = benchSize - offset
		}
		handle, err = backend.WriteChunk(ctx, handle, offset, bytes.NewReader(body[offset:offset+length]), length)
		if err != nil {
			b.Fatalf("WriteChunk(offset %d) error = %v", offset, err)
		}
	}
	return handle
}

func benchBody() []byte {
	body := make([]byte, benchSize)
	for index := range body {
		body[index] = byte(index % 251)
	}
	return body
}

func benchKey(kind string, index int) string {
	return fmt.Sprintf("bench/%s-%d", kind, index)
}

func openFilesystem(b *testing.B) storage.ObjectStorage {
	b.Helper()
	backend, err := filesystem.New(b.TempDir())
	if err != nil {
		b.Fatalf("filesystem.New() error = %v", err)
	}
	return backend
}

func openS3(b *testing.B) storage.ObjectStorage {
	b.Helper()
	endpoint := os.Getenv("CLYP_TEST_S3_ENDPOINT")
	accessKey := os.Getenv("CLYP_TEST_S3_ACCESS_KEY")
	secretKey := os.Getenv("CLYP_TEST_S3_SECRET_KEY")
	if endpoint == "" || accessKey == "" || secretKey == "" {
		b.Skip("set CLYP_TEST_S3_ENDPOINT, CLYP_TEST_S3_ACCESS_KEY and CLYP_TEST_S3_SECRET_KEY to benchmark S3")
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" {
		b.Fatalf("parse CLYP_TEST_S3_ENDPOINT: %v", err)
	}
	region := os.Getenv("CLYP_TEST_S3_REGION")
	if region == "" {
		region = "us-east-1"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := minio.New(parsed.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: parsed.Scheme == "https",
		Region: region,
	})
	if err != nil {
		b.Fatalf("create test client: %v", err)
	}
	bucket := "clyp-bench-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: region}); err != nil {
		b.Fatalf("create test bucket: %v", err)
	}
	b.Cleanup(func() {
		cleanupCtx := context.Background()
		for object := range client.ListObjects(cleanupCtx, bucket, minio.ListObjectsOptions{Recursive: true}) {
			if object.Err != nil {
				b.Errorf("list test bucket during cleanup: %v", object.Err)
				continue
			}
			if err := client.RemoveObject(cleanupCtx, bucket, object.Key, minio.RemoveObjectOptions{}); err != nil {
				b.Errorf("remove test object %q: %v", object.Key, err)
			}
		}
		if err := client.RemoveBucket(cleanupCtx, bucket); err != nil {
			b.Errorf("remove test bucket: %v", err)
		}
	})

	backend, err := s3.New(ctx, s3.Config{
		Endpoint:  endpoint,
		Bucket:    bucket,
		AccessKey: accessKey,
		SecretKey: secretKey,
		Region:    region,
	})
	if err != nil {
		b.Fatalf("s3.New() error = %v", err)
	}
	return backend
}
