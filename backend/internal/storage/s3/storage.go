package s3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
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

	// minPartSize is the smallest part S3 accepts for every part but the last.
	minPartSize = 5 << 20
	// defaultPartSize matches the client's chunk size, so a normal upload
	// streams each chunk straight into one part.
	defaultPartSize = 16 << 20
	// maxParts is the S3 limit on part numbers.
	maxParts = 10000
)

// Config contains the connection details for one S3-compatible bucket.
type Config struct {
	Endpoint     string
	Bucket       string
	AccessKey    string
	SecretKey    string
	SessionToken string
	Region       string
	// PresignDownloads enables direct download links. It is off when the
	// bucket endpoint is not reachable from a browser.
	PresignDownloads bool
	// Locker, when set, coordinates upload metadata changes across instances.
	// It is nil for single-instance deployments.
	Locker storage.KeyLocker
}

// Storage keeps an in-progress upload as an S3 multipart upload. Chunks that
// line up with the part grid become parts directly, so completion only commits
// the part list and moves no data. Chunks with other boundaries are kept as
// small fragment objects and joined into their part at completion.
type Storage struct {
	client           *minio.Client
	bucket           string
	presignDownloads bool
	locker           storage.KeyLocker
	mu               sync.Mutex
	// uploadLocks guards the part and fragment list of one upload. Chunk
	// bodies travel outside this lock, so several chunks of one file can
	// upload at once.
	uploadLocks map[string]*sync.Mutex
}

func (s *Storage) uploadLock(uploadID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uploadLocks == nil {
		s.uploadLocks = make(map[string]*sync.Mutex)
	}
	lock, ok := s.uploadLocks[uploadID]
	if !ok {
		lock = &sync.Mutex{}
		s.uploadLocks[uploadID] = lock
	}
	return lock
}

// lockUpload holds the in-process lock and the optional cross-instance lock
// for one upload. Callers must use it only around short metadata sections so
// chunk bodies can still travel in parallel.
func (s *Storage) lockUpload(ctx context.Context, uploadID string) (func(), error) {
	local := s.uploadLock(uploadID)
	local.Lock()
	if s.locker == nil {
		return local.Unlock, nil
	}
	release, err := s.locker.Lock(ctx, "clyp:upload:"+uploadID)
	if err != nil {
		local.Unlock()
		return nil, fmt.Errorf("s3 storage: lock upload: %w", err)
	}
	return func() {
		release()
		local.Unlock()
	}, nil
}

func (s *Storage) core() minio.Core {
	return minio.Core{Client: s.client}
}

type uploadState struct {
	ID          string          `json:"id"`
	Key         string          `json:"key"`
	Size        int64           `json:"size"`
	Offset      int64           `json:"offset"`
	PartSize    int64           `json:"part_size"`
	UploadID    string          `json:"upload_id,omitempty"`
	ContentType string          `json:"content_type,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	Parts       []partState     `json:"parts,omitempty"`
	Fragments   []fragmentState `json:"fragments,omitempty"`
}

// partState is one uploaded S3 part. Offset is the byte where the part starts.
type partState struct {
	Number int32  `json:"number"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	ETag   string `json:"etag"`
}

// fragmentState is a stored chunk that does not fill a whole part.
type fragmentState struct {
	Offset int64 `json:"offset"`
	Size   int64 `json:"size"`
}

var (
	_ storage.ObjectStorage = (*Storage)(nil)
	_ storage.ObjectLister  = (*Storage)(nil)
	_ storage.HealthChecker = (*Storage)(nil)
	_ storage.Presigner     = (*Storage)(nil)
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
		// Path-style requests put the bucket in the URL path, so a signed URL
		// can pass through the API server on the app domain unchanged.
		BucketLookup: minio.BucketLookupPath,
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

	return &Storage{client: client, bucket: cfg.Bucket, presignDownloads: cfg.PresignDownloads, locker: cfg.Locker}, nil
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

// BeginUpload starts a multipart upload and stores durable metadata for it.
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
		PartSize:    partSizeFor(opts.Size),
		ContentType: opts.ContentType,
		CreatedAt:   time.Now().UTC(),
	}
	if opts.Size > 0 {
		multipartID, err := s.core().NewMultipartUpload(ctx, s.bucket, key, minio.PutObjectOptions{
			ContentType: opts.ContentType,
		})
		if err != nil {
			return storage.UploadHandle{}, fmt.Errorf("s3 storage: start multipart upload: %w", err)
		}
		state.UploadID = multipartID
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveState(ctx, state); err != nil {
		if state.UploadID != "" {
			_ = s.core().AbortMultipartUpload(ctx, s.bucket, key, state.UploadID)
		}
		return storage.UploadHandle{}, fmt.Errorf("s3 storage: create upload metadata: %w", err)
	}
	return handleFromState(state), nil
}

// WriteChunk persists one chunk. Chunks may arrive in any order and may repeat.
// A chunk that starts on a part boundary and fills whole parts is streamed
// straight into those parts. Any other chunk is stored as a fragment object and
// joined into its part when the upload completes.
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

	// Check the bounds, then release the lock while the body uploads so other
	// chunks of the same file can travel at the same time.
	lock := s.uploadLock(upload.ID)
	lock.Lock()
	state, err := s.loadState(ctx, upload.ID)
	if err != nil {
		lock.Unlock()
		return upload, err
	}
	if upload.Key != "" && upload.Key != state.Key {
		lock.Unlock()
		return upload, storage.ErrUploadNotFound
	}
	if offset > state.Size || size > state.Size-offset {
		lock.Unlock()
		return upload, storage.ErrSizeExceeded
	}
	if size == 0 {
		lock.Unlock()
		return handleFromState(state), nil
	}
	aligned := offset%state.PartSize == 0 && (size%state.PartSize == 0 || offset+size == state.Size)
	lock.Unlock()

	if aligned {
		parts, err := s.uploadParts(ctx, state, offset, reader, size)
		if err != nil {
			return upload, err
		}
		unlock, err := s.lockUpload(ctx, upload.ID)
		if err != nil {
			return upload, err
		}
		defer unlock()
		state, err = s.loadState(ctx, upload.ID)
		if err != nil {
			return upload, err
		}
		state.Parts = mergeParts(state.Parts, parts)
		state.Offset = contiguousEnd(state)
		return s.saveHandle(ctx, state)
	}

	fragmentKey := fragmentObjectKey(state.ID, offset)
	counted := &countingReader{reader: io.LimitReader(reader, size)}
	if _, err := s.client.PutObject(ctx, s.bucket, fragmentKey, counted, size, minio.PutObjectOptions{
		ContentType: "application/octet-stream",
	}); err != nil {
		return upload, fmt.Errorf("s3 storage: write upload fragment: %w", err)
	}
	if counted.count != size {
		if err := s.client.RemoveObject(ctx, s.bucket, fragmentKey, minio.RemoveObjectOptions{}); err != nil {
			return upload, errors.Join(io.ErrUnexpectedEOF, fmt.Errorf("s3 storage: remove short fragment: %w", err))
		}
		return upload, io.ErrUnexpectedEOF
	}

	unlock, err := s.lockUpload(ctx, upload.ID)
	if err != nil {
		return upload, err
	}
	defer unlock()
	state, err = s.loadState(ctx, upload.ID)
	if err != nil {
		return upload, err
	}
	for _, fragment := range state.Fragments {
		if fragment.Offset == offset && fragment.Size == size {
			// A retried chunk that was already stored. Nothing to change.
			return handleFromState(state), nil
		}
		if fragment.Offset < offset+size && offset < fragment.Offset+fragment.Size {
			// A different chunk covers these bytes. Do not mix two versions.
			_ = s.client.RemoveObject(ctx, s.bucket, fragmentKey, minio.RemoveObjectOptions{})
			return upload, storage.ErrOffsetMismatch
		}
	}
	state.Fragments = append(state.Fragments, fragmentState{Offset: offset, Size: size})
	sort.Slice(state.Fragments, func(i, j int) bool { return state.Fragments[i].Offset < state.Fragments[j].Offset })
	state.Offset = contiguousEnd(state)
	return s.saveHandle(ctx, state)
}

// uploadParts streams one aligned chunk into the parts it covers.
func (s *Storage) uploadParts(ctx context.Context, state uploadState, offset int64, reader io.Reader, size int64) ([]partState, error) {
	if state.UploadID == "" {
		return nil, storage.ErrUploadNotFound
	}
	var parts []partState
	end := offset + size
	for start := offset; start < end; {
		number := int32(start/state.PartSize) + 1
		length := state.PartSize
		if remaining := state.Size - start; remaining < length {
			length = remaining
		}
		if start+length > end {
			length = end - start
		}
		counted := &countingReader{reader: io.LimitReader(reader, length)}
		part, err := s.core().PutObjectPart(ctx, s.bucket, state.Key, state.UploadID, int(number), counted, length,
			minio.PutObjectPartOptions{})
		if err != nil {
			return nil, fmt.Errorf("s3 storage: upload part %d: %w", number, err)
		}
		if counted.count != length {
			return nil, io.ErrUnexpectedEOF
		}
		parts = append(parts, partState{Number: number, Offset: start, Size: length, ETag: part.ETag})
		start += length
	}
	return parts, nil
}

// CompleteUpload commits the multipart upload. Parts that were stored as
// fragments are joined first; every other part is already in the bucket, so no
// file data passes through this server.
func (s *Storage) CompleteUpload(ctx context.Context, upload storage.UploadHandle) (storage.ObjectInfo, error) {
	if !storage.ValidUploadID(upload.ID) {
		return storage.ObjectInfo{}, storage.ErrUploadNotFound
	}

	unlock, err := s.lockUpload(ctx, upload.ID)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	defer unlock()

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
		err = s.finishMultipart(ctx, &state)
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

func (s *Storage) finishMultipart(ctx context.Context, state *uploadState) error {
	if state.UploadID == "" {
		return storage.ErrUploadNotFound
	}
	if err := s.joinFragmentParts(ctx, state); err != nil {
		return err
	}
	parts, err := s.verifiedParts(ctx, *state)
	if err != nil {
		return err
	}
	complete := make([]minio.CompletePart, 0, len(parts))
	for _, part := range parts {
		complete = append(complete, minio.CompletePart{PartNumber: int(part.Number), ETag: part.ETag})
	}
	if _, err := s.core().CompleteMultipartUpload(ctx, s.bucket, state.Key, state.UploadID, complete,
		minio.PutObjectOptions{ContentType: state.ContentType}); err != nil {
		return err
	}
	return nil
}

// joinFragmentParts uploads the parts that are still only covered by fragment
// objects. Those bytes pass through this server once, and only for chunks that
// did not line up with the part grid.
func (s *Storage) joinFragmentParts(ctx context.Context, state *uploadState) error {
	if len(state.Fragments) == 0 {
		return nil
	}
	uploaded := make(map[int32]bool, len(state.Parts))
	for _, part := range state.Parts {
		uploaded[part.Number] = true
	}
	for number := int32(1); int64(number) <= partCount(state.Size, state.PartSize); number++ {
		if uploaded[number] {
			continue
		}
		start := int64(number-1) * state.PartSize
		length := state.PartSize
		if remaining := state.Size - start; remaining < length {
			length = remaining
		}
		fragments := fragmentsCovering(state.Fragments, start, length)
		if fragments == nil {
			return storage.ErrIncomplete
		}
		part, err := s.assemblePart(ctx, *state, fragments, number, start, length)
		if err != nil {
			return err
		}
		state.Parts = mergeParts(state.Parts, []partState{part})
	}
	return nil
}

// assemblePart streams the fragments of one part into a single S3 part.
func (s *Storage) assemblePart(ctx context.Context, state uploadState, fragments []fragmentState, number int32, start, length int64) (partState, error) {
	reader, writer := io.Pipe()
	partCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)

	go func() {
		for _, fragment := range fragments {
			object, err := s.client.GetObject(partCtx, s.bucket, fragmentObjectKey(state.ID, fragment.Offset), minio.GetObjectOptions{})
			if err != nil {
				_ = writer.CloseWithError(err)
				done <- objectError(err)
				return
			}
			_, copyErr := io.CopyN(writer, object, fragment.Size)
			closeErr := object.Close()
			if copyErr != nil || closeErr != nil {
				copyErr = errors.Join(copyErr, closeErr)
				_ = writer.CloseWithError(copyErr)
				done <- copyErr
				return
			}
		}
		done <- writer.Close()
	}()

	part, err := s.core().PutObjectPart(ctx, s.bucket, state.Key, state.UploadID, int(number), reader, length,
		minio.PutObjectPartOptions{})
	if err != nil {
		cancel()
		_ = reader.CloseWithError(err)
	}
	copyErr := <-done
	_ = reader.Close()
	if err != nil {
		return partState{}, fmt.Errorf("s3 storage: upload part %d: %w", number, err)
	}
	if copyErr != nil {
		return partState{}, fmt.Errorf("s3 storage: join fragments for part %d: %w", number, copyErr)
	}
	return partState{Number: number, Offset: start, Size: length, ETag: part.ETag}, nil
}

// verifiedParts lists the parts the bucket holds and checks them against the
// recorded state, so a lost part write cannot produce a short object.
func (s *Storage) verifiedParts(ctx context.Context, state uploadState) ([]partState, error) {
	expected := make(map[int]partState, len(state.Parts))
	for _, part := range state.Parts {
		expected[int(part.Number)] = part
	}
	listed := make(map[int]minio.ObjectPart, len(expected))
	marker := 0
	for {
		result, err := s.core().ListObjectParts(ctx, s.bucket, state.Key, state.UploadID, marker, 1000)
		if err != nil {
			return nil, fmt.Errorf("s3 storage: list upload parts: %w", err)
		}
		for _, part := range result.ObjectParts {
			listed[part.PartNumber] = part
		}
		if !result.IsTruncated || result.NextPartNumberMarker <= marker {
			break
		}
		marker = result.NextPartNumberMarker
	}

	parts := make([]partState, 0, len(expected))
	for number, want := range expected {
		got, ok := listed[number]
		if !ok || got.Size != want.Size {
			return nil, storage.ErrIncomplete
		}
		parts = append(parts, partState{Number: want.Number, Offset: want.Offset, Size: want.Size, ETag: got.ETag})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].Number < parts[j].Number })
	if int64(len(parts)) != partCount(state.Size, state.PartSize) {
		return nil, storage.ErrIncomplete
	}
	return parts, nil
}

// AbortUpload removes the multipart upload, its fragments and its metadata. It
// is safe to repeat.
func (s *Storage) AbortUpload(ctx context.Context, upload storage.UploadHandle) error {
	if !storage.ValidUploadID(upload.ID) {
		return storage.ErrUploadNotFound
	}

	unlock, err := s.lockUpload(ctx, upload.ID)
	if err != nil {
		return err
	}
	defer unlock()

	state, err := s.loadState(ctx, upload.ID)
	if err == nil && upload.Key != "" && upload.Key != state.Key {
		return storage.ErrUploadNotFound
	}
	if err != nil && !errors.Is(err, storage.ErrUploadNotFound) {
		return err
	}
	var errs []error
	if err == nil && state.UploadID != "" {
		if abortErr := s.core().AbortMultipartUpload(ctx, s.bucket, state.Key, state.UploadID); abortErr != nil {
			errs = append(errs, fmt.Errorf("s3 storage: abort multipart upload: %w", abortErr))
		}
	}
	if removeErr := s.removeUploadArtifacts(ctx, upload.ID); removeErr != nil {
		errs = append(errs, removeErr)
	}
	return errors.Join(errs...)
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

// PresignGet returns a time-limited URL that reads the object straight from the
// bucket, so the download does not pass through this server. The bucket must
// allow the browser origin in its CORS rules for a browser to use the URL.
func (s *Storage) PresignGet(ctx context.Context, key string, ttl time.Duration, disposition string) (string, error) {
	if err := storage.ValidateObjectKey(key); err != nil {
		return "", err
	}
	if ttl <= 0 {
		return "", storage.ErrInvalidSize
	}
	if !s.presignDownloads {
		return "", errors.New("s3 storage: direct download links are disabled")
	}
	params := url.Values{}
	if disposition != "" {
		params.Set("response-content-disposition", disposition)
	}
	presigned, err := s.client.PresignedGetObject(ctx, s.bucket, key, ttl, params)
	if err != nil {
		return "", fmt.Errorf("s3 storage: presign object: %w", err)
	}
	return presigned.String(), nil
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

// partSizeFor picks the part size for one object. It keeps the part count under
// the S3 limit and never goes below the minimum part size.
func partSizeFor(size int64) int64 {
	partSize := int64(defaultPartSize)
	if size > 0 {
		needed := (size + maxParts - 1) / maxParts
		if needed > partSize {
			partSize = needed
		}
	}
	if partSize < minPartSize {
		partSize = minPartSize
	}
	const mib = 1 << 20
	if remainder := partSize % mib; remainder != 0 {
		partSize += mib - remainder
	}
	return partSize
}

func partCount(size, partSize int64) int64 {
	if size <= 0 || partSize <= 0 {
		return 0
	}
	return (size + partSize - 1) / partSize
}

// contiguousEnd reports how many bytes from 0 the parts and fragments cover.
func contiguousEnd(state uploadState) int64 {
	var end int64
	for _, part := range state.Parts {
		if part.Offset > end {
			break
		}
		if part.Offset+part.Size > end {
			end = part.Offset + part.Size
		}
	}
	for _, fragment := range state.Fragments {
		if fragment.Offset > end {
			break
		}
		if fragment.Offset+fragment.Size > end {
			end = fragment.Offset + fragment.Size
		}
	}
	return end
}

// mergeParts replaces parts with the same number and keeps the list ordered.
func mergeParts(existing, updates []partState) []partState {
	byNumber := make(map[int32]partState, len(existing)+len(updates))
	for _, part := range existing {
		byNumber[part.Number] = part
	}
	for _, part := range updates {
		byNumber[part.Number] = part
	}
	merged := make([]partState, 0, len(byNumber))
	for _, part := range byNumber {
		merged = append(merged, part)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].Number < merged[j].Number })
	return merged
}

// fragmentsCovering returns the fragments that exactly cover one part range, or
// nil when the range is not fully covered.
func fragmentsCovering(fragments []fragmentState, start, length int64) []fragmentState {
	end := start + length
	var covering []fragmentState
	cursor := start
	for _, fragment := range fragments {
		if fragment.Offset+fragment.Size <= start {
			continue
		}
		if fragment.Offset >= end {
			break
		}
		if fragment.Offset != cursor {
			return nil
		}
		covering = append(covering, fragment)
		cursor = fragment.Offset + fragment.Size
		if cursor >= end {
			break
		}
	}
	if cursor != end {
		return nil
	}
	return covering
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
	if state.PartSize == 0 {
		// Metadata from the old chunk-join layout. The client starts over.
		return uploadState{}, storage.ErrUploadNotFound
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

// saveHandle stores the advanced state and returns its handle.
func (s *Storage) saveHandle(ctx context.Context, state uploadState) (storage.UploadHandle, error) {
	if err := s.saveState(ctx, state); err != nil {
		return storage.UploadHandle{}, fmt.Errorf("s3 storage: advance upload metadata: %w", err)
	}
	return handleFromState(state), nil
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
	if state.Size > 0 {
		if state.UploadID == "" || state.PartSize < minPartSize {
			return errors.New("s3 storage: invalid multipart upload metadata")
		}
		if partCount(state.Size, state.PartSize) > maxParts {
			return errors.New("s3 storage: upload needs too many parts")
		}
	}

	var previousEnd int64
	for _, part := range state.Parts {
		expected := state.PartSize
		if remaining := state.Size - part.Offset; remaining < expected {
			expected = remaining
		}
		if part.Number < 1 || part.Offset != int64(part.Number-1)*state.PartSize ||
			part.Size != expected || part.ETag == "" ||
			part.Offset < previousEnd || part.Offset+part.Size > state.Size {
			return errors.New("s3 storage: invalid upload part metadata")
		}
		previousEnd = part.Offset + part.Size
	}

	previousEnd = 0
	for _, fragment := range state.Fragments {
		if fragment.Size <= 0 || fragment.Offset < previousEnd || fragment.Offset+fragment.Size > state.Size {
			return errors.New("s3 storage: invalid upload fragment metadata")
		}
		previousEnd = fragment.Offset + fragment.Size
	}
	if contiguousEnd(state) != state.Offset {
		return errors.New("s3 storage: upload offset does not match stored data")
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

func fragmentObjectKey(uploadID string, offset int64) string {
	return uploadPrefix + uploadID + "/fragments/" + strconv.FormatInt(offset, 10)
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
