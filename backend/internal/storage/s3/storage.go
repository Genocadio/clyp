package s3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/storage"
)

const (
	internalPrefix     = ".__clyp-internal/"
	uploadPrefix       = internalPrefix + "uploads/"
	healthPrefix       = internalPrefix + "health/"
	maxManifestSize    = 1 << 20
	defaultS3Region    = "us-east-1"
	uploadMetadataName = "meta.json"
)

// Config contains the connection details for one S3-compatible bucket.
type Config struct {
	Endpoint     string
	Bucket       string
	AccessKey    string
	SecretKey    string
	SessionToken string
	Region       string
}

// Storage stores in-progress chunks and upload state in the configured bucket,
// then streams them into the final object at completion.
type Storage struct {
	client *minio.Client
	bucket string
	mu     sync.Mutex
}

type uploadState struct {
	ID          string       `json:"id"`
	Key         string       `json:"key"`
	Size        int64        `json:"size"`
	Offset      int64        `json:"offset"`
	ContentType string       `json:"content_type,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	Chunks      []chunkState `json:"chunks,omitempty"`
}

type chunkState struct {
	Offset int64 `json:"offset"`
	Size   int64 `json:"size"`
}

var (
	_ storage.ObjectStorage = (*Storage)(nil)
	_ storage.ObjectLister  = (*Storage)(nil)
	_ storage.HealthChecker = (*Storage)(nil)
)

// New connects to an existing bucket. It does not create buckets or change
// bucket policies, so the deployment can use least-privilege credentials.
func New(ctx context.Context, cfg Config) (*Storage, error) {
	endpoint, err := url.Parse(strings.TrimSpace(cfg.Endpoint))
	if err != nil || endpoint.Host == "" ||
		(endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		(endpoint.Path != "" && endpoint.Path != "/") {
		return nil, errors.New("s3 storage: endpoint must be an http or https URL without a path")
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("s3 storage: bucket is required")
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3 storage: access key and secret key are required")
	}
	if cfg.Region == "" {
		cfg.Region = defaultS3Region
	}

	client, err := minio.New(endpoint.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, cfg.SessionToken),
		Secure: endpoint.Scheme == "https",
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("s3 storage: configure client: %w", err)
	}

	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("s3 storage: check bucket: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("s3 storage: bucket %q does not exist", cfg.Bucket)
	}

	return &Storage{client: client, bucket: cfg.Bucket}, nil
}

// Ping verifies the bucket is reachable and writable, then removes its probe.
func (s *Storage) Ping(ctx context.Context) error {
	probeID, err := id.New("probe")
	if err != nil {
		return err
	}
	key := healthPrefix + probeID
	_, putErr := s.client.PutObject(ctx, s.bucket, key, strings.NewReader("ok"), 2, minio.PutObjectOptions{
		ContentType: "text/plain",
	})
	removeErr := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	var errs []error
	if putErr != nil {
		errs = append(errs, fmt.Errorf("s3 storage: write readiness probe: %w", putErr))
	}
	if removeErr != nil {
		errs = append(errs, fmt.Errorf("s3 storage: remove readiness probe: %w", removeErr))
	}
	return errors.Join(errs...)
}

// BeginUpload creates durable metadata for a resumable upload in the bucket.
func (s *Storage) BeginUpload(ctx context.Context, key string, opts storage.UploadOptions) (storage.UploadHandle, error) {
	if err := storage.ValidateObjectKey(key); err != nil {
		return storage.UploadHandle{}, err
	}
	if opts.Size < 0 {
		return storage.UploadHandle{}, storage.ErrInvalidSize
	}

	uploadID, err := id.New("upl")
	if err != nil {
		return storage.UploadHandle{}, err
	}
	state := uploadState{
		ID:          uploadID,
		Key:         key,
		Size:        opts.Size,
		ContentType: opts.ContentType,
		CreatedAt:   time.Now().UTC(),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveState(ctx, state); err != nil {
		return storage.UploadHandle{}, fmt.Errorf("s3 storage: create upload metadata: %w", err)
	}
	return handleFromState(state), nil
}

// WriteChunk persists one chunk before advancing the durable upload offset.
func (s *Storage) WriteChunk(ctx context.Context, upload storage.UploadHandle, offset int64, reader io.Reader, size int64) (storage.UploadHandle, error) {
	if reader == nil {
		return upload, errors.New("s3 storage: nil chunk reader")
	}
	if offset < 0 || size < 0 {
		return upload, storage.ErrInvalidSize
	}
	if !storage.ValidUploadID(upload.ID) {
		return upload, storage.ErrUploadNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadState(ctx, upload.ID)
	if err != nil {
		return upload, err
	}
	if upload.Key != "" && upload.Key != state.Key {
		return upload, storage.ErrUploadNotFound
	}
	if offset != state.Offset {
		return upload, storage.ErrOffsetMismatch
	}
	if offset > state.Size || size > state.Size-offset {
		return upload, storage.ErrSizeExceeded
	}
	if size == 0 {
		return handleFromState(state), nil
	}

	state.Chunks = append(state.Chunks, chunkState{Offset: offset, Size: size})
	state.Offset += size
	encodedState, err := encodeState(state)
	if err != nil {
		return upload, err
	}

	chunkKey := chunkObjectKey(state.ID, offset)
	counted := &countingReader{reader: io.LimitReader(reader, size)}
	if _, err := s.client.PutObject(ctx, s.bucket, chunkKey, counted, size, minio.PutObjectOptions{
		ContentType: "application/octet-stream",
	}); err != nil {
		return upload, fmt.Errorf("s3 storage: write upload chunk: %w", err)
	}
	if counted.count != size {
		if err := s.client.RemoveObject(ctx, s.bucket, chunkKey, minio.RemoveObjectOptions{}); err != nil {
			return upload, errors.Join(io.ErrUnexpectedEOF, fmt.Errorf("s3 storage: remove short chunk: %w", err))
		}
		return upload, io.ErrUnexpectedEOF
	}

	if err := s.putState(ctx, state.ID, encodedState); err != nil {
		return upload, fmt.Errorf("s3 storage: advance upload metadata: %w", err)
	}
	return handleFromState(state), nil
}

// CompleteUpload streams the persisted chunks into the final object.
func (s *Storage) CompleteUpload(ctx context.Context, upload storage.UploadHandle) (storage.ObjectInfo, error) {
	if !storage.ValidUploadID(upload.ID) {
		return storage.ObjectInfo{}, storage.ErrUploadNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadState(ctx, upload.ID)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if upload.Key != "" && upload.Key != state.Key {
		return storage.ObjectInfo{}, storage.ErrUploadNotFound
	}
	if state.Offset != state.Size {
		return storage.ObjectInfo{}, storage.ErrIncomplete
	}

	if state.Size == 0 {
		_, err = s.client.PutObject(ctx, s.bucket, state.Key, bytes.NewReader(nil), 0, minio.PutObjectOptions{
			ContentType: state.ContentType,
		})
	} else {
		err = s.completeFromChunks(ctx, state)
	}
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("s3 storage: finalize upload: %w", err)
	}

	info, err := s.Stat(ctx, state.Key)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("s3 storage: stat finalized object: %w", err)
	}
	if err := s.removeUploadArtifacts(ctx, state.ID); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("s3 storage: remove completed upload data: %w", err)
	}
	return info, nil
}

// AbortUpload removes the manifest and all chunks. It is safe to repeat.
func (s *Storage) AbortUpload(ctx context.Context, upload storage.UploadHandle) error {
	if !storage.ValidUploadID(upload.ID) {
		return storage.ErrUploadNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadState(ctx, upload.ID)
	if err == nil && upload.Key != "" && upload.Key != state.Key {
		return storage.ErrUploadNotFound
	}
	if err != nil && !errors.Is(err, storage.ErrUploadNotFound) {
		return err
	}
	return s.removeUploadArtifacts(ctx, upload.ID)
}

// ResumeUpload reads durable metadata so uploads survive process restarts.
func (s *Storage) ResumeUpload(ctx context.Context, uploadID string) (storage.UploadHandle, error) {
	if !storage.ValidUploadID(uploadID) {
		return storage.UploadHandle{}, storage.ErrUploadNotFound
	}
	state, err := s.loadState(ctx, uploadID)
	if err != nil {
		return storage.UploadHandle{}, err
	}
	return handleFromState(state), nil
}

// Get opens an existing object for reading.
func (s *Storage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := storage.ValidateObjectKey(key); err != nil {
		return nil, err
	}
	if _, err := s.Stat(ctx, key); err != nil {
		return nil, err
	}
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, objectError(err)
	}
	return object, nil
}

// GetRange returns up to length bytes starting at offset.
func (s *Storage) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if err := storage.ValidateObjectKey(key); err != nil {
		return nil, err
	}
	if offset < 0 || length < 0 {
		return nil, storage.ErrInvalidSize
	}
	info, err := s.Stat(ctx, key)
	if err != nil {
		return nil, err
	}
	if length == 0 || offset >= info.Size {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if length > info.Size-offset {
		length = info.Size - offset
	}

	options := minio.GetObjectOptions{}
	if err := options.SetRange(offset, offset+length-1); err != nil {
		return nil, fmt.Errorf("s3 storage: set object range: %w", err)
	}
	object, err := s.client.GetObject(ctx, s.bucket, key, options)
	if err != nil {
		return nil, objectError(err)
	}
	return object, nil
}

// Delete removes a finalized object. Missing objects are treated as deleted.
func (s *Storage) Delete(ctx context.Context, key string) error {
	if err := storage.ValidateObjectKey(key); err != nil {
		return err
	}
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return objectError(err)
	}
	return nil
}

// Stat returns metadata for a finalized object.
func (s *Storage) Stat(ctx context.Context, key string) (storage.ObjectInfo, error) {
	if err := storage.ValidateObjectKey(key); err != nil {
		return storage.ObjectInfo{}, err
	}
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return storage.ObjectInfo{}, objectError(err)
	}
	return storage.ObjectInfo{Key: info.Key, Size: info.Size, ModTime: info.LastModified.UTC()}, nil
}

// ListObjects returns finalized objects and hides Clyp's in-progress state.
func (s *Storage) ListObjects(ctx context.Context) ([]storage.ObjectInfo, error) {
	var objects []storage.ObjectInfo
	var listErr error
	for object := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Recursive: true}) {
		if object.Err != nil {
			listErr = errors.Join(listErr, object.Err)
			continue
		}
		if strings.HasPrefix(object.Key, internalPrefix) {
			continue
		}
		objects = append(objects, storage.ObjectInfo{
			Key:     object.Key,
			Size:    object.Size,
			ModTime: object.LastModified.UTC(),
		})
	}
	if listErr != nil {
		return nil, fmt.Errorf("s3 storage: list objects: %w", listErr)
	}
	return objects, nil
}

func (s *Storage) completeFromChunks(ctx context.Context, state uploadState) error {
	reader, writer := io.Pipe()
	copyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	copyDone := make(chan error, 1)

	go func() {
		for _, chunk := range state.Chunks {
			object, err := s.client.GetObject(copyCtx, s.bucket, chunkObjectKey(state.ID, chunk.Offset), minio.GetObjectOptions{})
			if err != nil {
				_ = writer.CloseWithError(err)
				copyDone <- objectError(err)
				return
			}
			_, copyErr := io.CopyN(writer, object, chunk.Size)
			closeErr := object.Close()
			if copyErr != nil || closeErr != nil {
				copyErr = errors.Join(copyErr, closeErr)
				_ = writer.CloseWithError(copyErr)
				copyDone <- copyErr
				return
			}
		}
		copyDone <- writer.Close()
	}()

	_, putErr := s.client.PutObject(ctx, s.bucket, state.Key, reader, state.Size, minio.PutObjectOptions{
		ContentType: state.ContentType,
	})
	if putErr != nil {
		cancel()
		_ = reader.CloseWithError(putErr)
	}
	copyErr := <-copyDone
	_ = reader.Close()
	if putErr != nil {
		return putErr
	}
	return copyErr
}

func (s *Storage) loadState(ctx context.Context, uploadID string) (uploadState, error) {
	object, err := s.client.GetObject(ctx, s.bucket, metadataKey(uploadID), minio.GetObjectOptions{})
	if err != nil {
		return uploadState{}, uploadStateError(err)
	}
	data, readErr := io.ReadAll(io.LimitReader(object, maxManifestSize+1))
	closeErr := object.Close()
	if readErr != nil {
		return uploadState{}, uploadStateError(readErr)
	}
	if closeErr != nil {
		return uploadState{}, closeErr
	}
	if len(data) > maxManifestSize {
		return uploadState{}, errors.New("s3 storage: upload metadata is too large")
	}

	var state uploadState
	if err := json.Unmarshal(data, &state); err != nil {
		return uploadState{}, fmt.Errorf("s3 storage: decode upload metadata: %w", err)
	}
	if err := validateState(uploadID, state); err != nil {
		return uploadState{}, err
	}
	return state, nil
}

func (s *Storage) saveState(ctx context.Context, state uploadState) error {
	data, err := encodeState(state)
	if err != nil {
		return err
	}
	return s.putState(ctx, state.ID, data)
}

func (s *Storage) putState(ctx context.Context, uploadID string, data []byte) error {
	if _, err := s.client.PutObject(ctx, s.bucket, metadataKey(uploadID), bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{
		ContentType: "application/json",
	}); err != nil {
		return err
	}
	return nil
}

func encodeState(state uploadState) ([]byte, error) {
	data, err := json.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("s3 storage: encode upload metadata: %w", err)
	}
	if len(data) > maxManifestSize {
		return nil, errors.New("s3 storage: upload metadata is too large; use larger upload chunks")
	}
	return data, nil
}

func (s *Storage) removeUploadArtifacts(ctx context.Context, uploadID string) error {
	prefix := uploadPrefix + uploadID + "/"
	var errs []error
	for object := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}) {
		if object.Err != nil {
			errs = append(errs, object.Err)
			continue
		}
		if err := s.client.RemoveObject(ctx, s.bucket, object.Key, minio.RemoveObjectOptions{}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func validateState(uploadID string, state uploadState) error {
	if state.ID != uploadID || storage.ValidateObjectKey(state.Key) != nil ||
		state.Size < 0 || state.Offset < 0 || state.Offset > state.Size {
		return errors.New("s3 storage: invalid upload metadata")
	}
	var offset int64
	for _, chunk := range state.Chunks {
		if chunk.Offset != offset || chunk.Size <= 0 || chunk.Size > state.Offset-offset {
			return errors.New("s3 storage: invalid upload chunk metadata")
		}
		offset += chunk.Size
	}
	if offset != state.Offset {
		return errors.New("s3 storage: upload offset does not match stored chunks")
	}
	return nil
}

func handleFromState(state uploadState) storage.UploadHandle {
	return storage.UploadHandle{
		ID:          state.ID,
		Key:         state.Key,
		Offset:      state.Offset,
		Size:        state.Size,
		ContentType: state.ContentType,
		CreatedAt:   state.CreatedAt,
	}
}

func metadataKey(uploadID string) string {
	return uploadPrefix + uploadID + "/" + uploadMetadataName
}

func chunkObjectKey(uploadID string, offset int64) string {
	return uploadPrefix + uploadID + "/chunks/" + strconv.FormatInt(offset, 10)
}

func objectError(err error) error {
	if err == nil {
		return nil
	}
	response := minio.ToErrorResponse(err)
	switch response.Code {
	case "NoSuchKey", "NoSuchObject":
		return fmt.Errorf("%w: %s", storage.ErrNotFound, response.Code)
	default:
		return err
	}
}

func uploadStateError(err error) error {
	err = objectError(err)
	if errors.Is(err, storage.ErrNotFound) {
		return storage.ErrUploadNotFound
	}
	return err
}

type countingReader struct {
	reader io.Reader
	count  int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.count += int64(n)
	return n, err
}
