// Package storage defines the ObjectStorage abstraction used by uploads and
// downloads. Implementations live in subpackages and must not expose
// user-controlled storage paths.
package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

var (
	ErrNotFound       = errors.New("storage: object not found")
	ErrUploadNotFound = errors.New("storage: upload not found")
	ErrInvalidKey     = errors.New("storage: invalid object key")
	ErrInvalidSize    = errors.New("storage: invalid size")
	ErrOffsetMismatch = errors.New("storage: chunk offset does not match upload position")
	ErrSizeExceeded   = errors.New("storage: upload exceeds declared size")
	ErrIncomplete     = errors.New("storage: upload is incomplete")
)

// UploadOptions describes a newly created upload.
type UploadOptions struct {
	// Size is the exact expected object size in bytes. Deferred-length uploads
	// are not supported.
	Size        int64
	ContentType string
}

// UploadHandle identifies an in-progress upload and its persisted offset.
type UploadHandle struct {
	ID          string
	Key         string
	Offset      int64
	Size        int64
	ContentType string
	CreatedAt   time.Time
}

// ObjectInfo describes a finalized object.
type ObjectInfo struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// ObjectLister enumerates finalized objects so the cleanup worker can find
// objects that no upload session references. It is optional: a backend that
// cannot enumerate objects simply does not implement it, and reconciliation is
// skipped.
type ObjectLister interface {
	ListObjects(ctx context.Context) ([]ObjectInfo, error)
}

// KeyLocker serializes work on one key across server instances. Lock blocks
// until the key is free or ctx ends, and returns a function that releases it.
type KeyLocker interface {
	Lock(ctx context.Context, key string) (func(), error)
}

// HealthChecker verifies that the storage backend is available for writes.
type HealthChecker interface {
	Ping(ctx context.Context) error
}

// Presigner returns a time-limited URL that reads an object straight from the
// backend, so a download does not pass through the application server. A
// backend that cannot do this does not implement the interface, and downloads
// keep streaming through the server.
type Presigner interface {
	PresignGet(ctx context.Context, key string, ttl time.Duration, disposition string) (string, error)
}

// CheckHealth probes a storage backend when it supports health checks.
func CheckHealth(ctx context.Context, objectStorage ObjectStorage) error {
	checker, ok := objectStorage.(HealthChecker)
	if !ok {
		return errors.New("storage: health check is not supported")
	}
	return checker.Ping(ctx)
}

// ObjectStorage is the storage abstraction shared by Clyp Cloud and Clyp Local.
//
// WriteChunk returns an advanced handle so callers cannot drift from the
// persisted upload offset. Implementations must validate offsets and declared
// sizes themselves rather than trusting the caller.
type ObjectStorage interface {
	BeginUpload(ctx context.Context, key string, opts UploadOptions) (UploadHandle, error)
	WriteChunk(ctx context.Context, upload UploadHandle, offset int64, reader io.Reader, size int64) (UploadHandle, error)
	CompleteUpload(ctx context.Context, upload UploadHandle) (ObjectInfo, error)
	AbortUpload(ctx context.Context, upload UploadHandle) error
	ResumeUpload(ctx context.Context, uploadID string) (UploadHandle, error)

	Get(ctx context.Context, key string) (io.ReadCloser, error)
	GetRange(ctx context.Context, key string, offset int64, length int64) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Stat(ctx context.Context, key string) (ObjectInfo, error)
}
