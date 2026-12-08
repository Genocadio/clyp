package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"clyp.app/backend/internal/storage"
)

func TestMinIOLifecycle(t *testing.T) {
	endpoint := os.Getenv("CLYP_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("CLYP_TEST_S3_ENDPOINT is not set")
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatalf("parse test endpoint: %v", err)
	}
	host, _, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("test endpoint must include a loopback host and port: %v", err)
	}
	if host != "localhost" && host != "127.0.0.1" && host != "::1" {
		t.Fatalf("refusing to run integration tests against non-loopback host %q", host)
	}

	accessKey := os.Getenv("CLYP_TEST_S3_ACCESS_KEY")
	secretKey := os.Getenv("CLYP_TEST_S3_SECRET_KEY")
	if accessKey == "" || secretKey == "" {
		t.Skip("CLYP_TEST_S3_ACCESS_KEY and CLYP_TEST_S3_SECRET_KEY are required")
	}
	region := os.Getenv("CLYP_TEST_S3_REGION")
	if region == "" {
		region = defaultS3Region
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := minio.New(parsed.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: parsed.Scheme == "https",
		Region: region,
	})
	if err != nil {
		t.Fatalf("create test client: %v", err)
	}

	bucket := "clyp-test-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: region}); err != nil {
		t.Fatalf("create test bucket: %v", err)
	}
	t.Cleanup(func() {
		for object := range client.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Recursive: true}) {
			if object.Err != nil {
				t.Errorf("list test bucket during cleanup: %v", object.Err)
				continue
			}
			if err := client.RemoveObject(context.Background(), bucket, object.Key, minio.RemoveObjectOptions{}); err != nil {
				t.Errorf("remove test object %q: %v", object.Key, err)
			}
		}
		if err := client.RemoveBucket(context.Background(), bucket); err != nil {
			t.Errorf("remove test bucket: %v", err)
		}
	})

	cfg := Config{
		Endpoint:  endpoint,
		Bucket:    bucket,
		AccessKey: accessKey,
		SecretKey: secretKey,
		Region:    region,
	}
	backend, err := New(ctx, cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := backend.Ping(ctx); err != nil {
		t.Fatalf("Ping() error = %v", err)
	}

	const key = "shares/shr_minio/items/itm_minio"
	handle, err := backend.BeginUpload(ctx, key, storage.UploadOptions{Size: 11, ContentType: "text/plain"})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	if _, err := backend.WriteChunk(ctx, handle, 1, strings.NewReader("x"), 1); !errors.Is(err, storage.ErrOffsetMismatch) {
		t.Errorf("WriteChunk(wrong offset) error = %v, want ErrOffsetMismatch", err)
	}
	if _, err := backend.WriteChunk(ctx, handle, 0, strings.NewReader("short"), 6); err == nil {
		t.Fatal("WriteChunk(short body) error = nil, want an error")
	}
	if _, err := backend.CompleteUpload(ctx, handle); !errors.Is(err, storage.ErrIncomplete) {
		t.Errorf("CompleteUpload(incomplete) error = %v, want ErrIncomplete", err)
	}
	handle, err = backend.WriteChunk(ctx, handle, 0, strings.NewReader("hello "), 6)
	if err != nil {
		t.Fatalf("WriteChunk(first) error = %v", err)
	}

	restarted, err := New(ctx, cfg)
	if err != nil {
		t.Fatalf("New(restarted) error = %v", err)
	}
	handle, err = restarted.ResumeUpload(ctx, handle.ID)
	if err != nil {
		t.Fatalf("ResumeUpload() error = %v", err)
	}
	if handle.Offset != 6 {
		t.Fatalf("resumed offset = %d, want 6", handle.Offset)
	}
	intermediateObjects, err := restarted.ListObjects(ctx)
	if err != nil {
		t.Fatalf("ListObjects(in-progress) error = %v", err)
	}
	if len(intermediateObjects) != 0 {
		t.Errorf("ListObjects(in-progress) exposed internal upload objects: %+v", intermediateObjects)
	}
	handle, err = restarted.WriteChunk(ctx, handle, 6, strings.NewReader("world"), 5)
	if err != nil {
		t.Fatalf("WriteChunk(second) error = %v", err)
	}

	info, err := restarted.CompleteUpload(ctx, handle)
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if info.Size != 11 {
		t.Errorf("completed size = %d, want 11", info.Size)
	}

	reader, err := restarted.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if string(content) != "hello world" {
		t.Errorf("Get() content = %q, want %q", content, "hello world")
	}

	rangeReader, err := restarted.GetRange(ctx, key, 6, 5)
	if err != nil {
		t.Fatalf("GetRange() error = %v", err)
	}
	rangeContent, err := io.ReadAll(rangeReader)
	if err != nil {
		t.Fatalf("ReadAll(range) error = %v", err)
	}
	if err := rangeReader.Close(); err != nil {
		t.Fatalf("Close(range) error = %v", err)
	}
	if string(rangeContent) != "world" {
		t.Errorf("GetRange() content = %q, want %q", rangeContent, "world")
	}
	pastEnd, err := restarted.GetRange(ctx, key, 100, 5)
	if err != nil {
		t.Fatalf("GetRange(past end) error = %v", err)
	}
	pastEndContent, err := io.ReadAll(pastEnd)
	if err != nil {
		t.Fatalf("ReadAll(past end) error = %v", err)
	}
	if err := pastEnd.Close(); err != nil {
		t.Fatalf("Close(past end) error = %v", err)
	}
	if len(pastEndContent) != 0 {
		t.Errorf("GetRange(past end) returned %d bytes, want none", len(pastEndContent))
	}

	objects, err := restarted.ListObjects(ctx)
	if err != nil {
		t.Fatalf("ListObjects() error = %v", err)
	}
	if len(objects) != 1 || objects[0].Key != key {
		t.Errorf("ListObjects() = %+v, want only %q", objects, key)
	}
	if _, err := restarted.Stat(ctx, "shares/missing/items/itm_missing"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat(missing) error = %v, want ErrNotFound", err)
	}

	if err := restarted.Delete(ctx, key); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if err := restarted.Delete(ctx, key); err != nil {
		t.Errorf("Delete(missing) error = %v, want nil", err)
	}

	empty, err := restarted.BeginUpload(ctx, "shares/shr_minio/items/itm_empty", storage.UploadOptions{Size: 0})
	if err != nil {
		t.Fatalf("BeginUpload(empty) error = %v", err)
	}
	if _, err := restarted.CompleteUpload(ctx, empty); err != nil {
		t.Fatalf("CompleteUpload(empty) error = %v", err)
	}

	aborted, err := restarted.BeginUpload(ctx, "shares/shr_minio/items/itm_abort", storage.UploadOptions{Size: 1})
	if err != nil {
		t.Fatalf("BeginUpload(abort) error = %v", err)
	}
	if err := restarted.AbortUpload(ctx, aborted); err != nil {
		t.Fatalf("AbortUpload() error = %v", err)
	}
	if err := restarted.AbortUpload(ctx, aborted); err != nil {
		t.Errorf("AbortUpload(repeated) error = %v, want nil", err)
	}
	if _, err := restarted.ResumeUpload(ctx, aborted.ID); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Errorf("ResumeUpload(aborted) error = %v, want ErrUploadNotFound", err)
	}

	const largeSize = 17 << 20
	large, err := restarted.BeginUpload(ctx, "shares/shr_minio/items/itm_large", storage.UploadOptions{Size: largeSize})
	if err != nil {
		t.Fatalf("BeginUpload(large) error = %v", err)
	}
	large, err = restarted.WriteChunk(ctx, large, 0, bytes.NewReader(make([]byte, largeSize)), largeSize)
	if err != nil {
		t.Fatalf("WriteChunk(large) error = %v", err)
	}
	largeInfo, err := restarted.CompleteUpload(ctx, large)
	if err != nil {
		t.Fatalf("CompleteUpload(large) error = %v", err)
	}
	if largeInfo.Size != largeSize {
		t.Errorf("large object size = %d, want %d", largeInfo.Size, largeSize)
	}
}
