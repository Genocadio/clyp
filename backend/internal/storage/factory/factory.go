package factory

import (
	"context"
	"fmt"

	"clyp.app/backend/internal/config"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/storage/filesystem"
	"clyp.app/backend/internal/storage/s3"
)

// Open constructs the configured object-storage backend.
func Open(ctx context.Context, cfg config.ObjectStorage, dataDir string) (storage.ObjectStorage, error) {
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
		})
	default:
		return nil, fmt.Errorf("storage: unsupported driver %q", cfg.Driver)
	}
}
