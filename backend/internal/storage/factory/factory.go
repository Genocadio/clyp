package factory

import (
	"context"
	"fmt"

	"clyp.app/backend/internal/config"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/storage/filesystem"
	"clyp.app/backend/internal/storage/s3"
)

// Option configures optional storage behavior.
type Option func(*options)

type options struct {
	locker storage.KeyLocker
}

// WithKeyLocker coordinates upload metadata changes across API instances.
func WithKeyLocker(locker storage.KeyLocker) Option {
	return func(o *options) { o.locker = locker }
}

// Open constructs the configured object-storage backend.
func Open(ctx context.Context, cfg config.ObjectStorage, dataDir string, opts ...Option) (storage.ObjectStorage, error) {
	var applied options
	for _, opt := range opts {
		opt(&applied)
	}
	switch cfg.Driver {
	case "filesystem":
		return filesystem.New(dataDir)
	case "s3":
		return s3.New(ctx, s3.Config{
			Endpoint:         cfg.S3Endpoint,
			Bucket:           cfg.S3Bucket,
			AccessKey:        cfg.S3AccessKey,
			SecretKey:        cfg.S3SecretKey,
			SessionToken:     cfg.S3SessionToken,
			Region:           cfg.S3Region,
			PresignDownloads: cfg.S3PresignDownloads,
			Locker:           applied.locker,
		})
	default:
		return nil, fmt.Errorf("storage: unsupported driver %q", cfg.Driver)
	}
}
