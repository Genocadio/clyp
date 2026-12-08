// Package filesystem implements the storage.ObjectStorage contract on the
// local filesystem for Clyp Local.
package filesystem

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/storage"
)

const (
	objectsDirName = "objects"
	uploadsDirName = "uploads"
	uploadDataName = "data"
	uploadMetaName = "meta.json"

	dirPerm  = 0o700
	filePerm = 0o600
)

// Storage stores finalized objects under <root>/objects and in-progress uploads
// under <root>/uploads. Completed uploads are finalized with an atomic rename
// within the same filesystem.
type Storage struct {
	root       string
	objectsDir string
	uploadsDir string

	// mu serializes upload mutations. Per-upload locking is a follow-up before
	// concurrent transfer load testing.
	mu sync.Mutex
}

// New creates the storage directories under root if they do not exist.
func New(root string) (*Storage, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("filesystem storage: root is required")
	}

	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("filesystem storage: resolve root: %w", err)
	}

	s := &Storage{
		root:       absolute,
		objectsDir: filepath.Join(absolute, objectsDirName),
		uploadsDir: filepath.Join(absolute, uploadsDirName),
	}

	for _, dir := range []string{s.objectsDir, s.uploadsDir} {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return nil, fmt.Errorf("filesystem storage: create %s: %w", dir, err)
		}
	}
	return s, nil
}

// Root returns the absolute storage root.
func (s *Storage) Root() string {
	return s.root
}

// Ping verifies storage can accept writes: both directories exist and a probe
// file can be created under the root. Readiness uses it so a missing volume, a
// read-only mount, or a full disk takes the server out of rotation.
func (s *Storage) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	for _, dir := range []string{s.objectsDir, s.uploadsDir} {
		info, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("filesystem storage: stat %s: %w", dir, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("filesystem storage: %s is not a directory", dir)
		}
	}

	probe, err := os.CreateTemp(s.root, ".ready-*")
	if err != nil {
		return fmt.Errorf("filesystem storage: write probe: %w", err)
	}
	name := probe.Name()
	defer os.Remove(name)

	if _, err := probe.Write([]byte("ok")); err != nil {
		_ = probe.Close()
		return fmt.Errorf("filesystem storage: write probe: %w", err)
	}
	if err := probe.Close(); err != nil {
		return fmt.Errorf("filesystem storage: close probe: %w", err)
	}
	return nil
}

// BeginUpload creates a temporary upload with persisted metadata.
func (s *Storage) BeginUpload(ctx context.Context, key string, opts storage.UploadOptions) (storage.UploadHandle, error) {
	if err := ctx.Err(); err != nil {
		return storage.UploadHandle{}, err
	}
	if !validKey(key) {
		return storage.UploadHandle{}, storage.ErrInvalidKey
	}
	if opts.Size < 0 {
		return storage.UploadHandle{}, storage.ErrInvalidSize
	}

	uploadID, err := id.New("upl")
	if err != nil {
		return storage.UploadHandle{}, err
	}

	dir := filepath.Join(s.uploadsDir, uploadID)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return storage.UploadHandle{}, fmt.Errorf("filesystem storage: create upload directory: %w", err)
	}

	cleanup := func() {
		_ = os.RemoveAll(dir)
	}

	data, err := os.OpenFile(filepath.Join(dir, uploadDataName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
	if err != nil {
		cleanup()
		return storage.UploadHandle{}, fmt.Errorf("filesystem storage: create upload data: %w", err)
	}
	if err := data.Close(); err != nil {
		cleanup()
		return storage.UploadHandle{}, fmt.Errorf("filesystem storage: close upload data: %w", err)
	}

	meta := uploadMeta{
		ID:          uploadID,
		Key:         key,
		Size:        opts.Size,
		ContentType: opts.ContentType,
		CreatedAt:   time.Now().UTC(),
	}
	if err := writeMeta(dir, meta); err != nil {
		cleanup()
		return storage.UploadHandle{}, err
	}

	return handleFromMeta(meta, 0), nil
}

// WriteChunk appends exactly size bytes at offset. The offset must equal the
// current persisted upload size.
func (s *Storage) WriteChunk(ctx context.Context, upload storage.UploadHandle, offset int64, reader io.Reader, size int64) (storage.UploadHandle, error) {
	if err := ctx.Err(); err != nil {
		return upload, err
	}
	if reader == nil {
		return upload, errors.New("filesystem storage: nil chunk reader")
	}
	if offset < 0 || size < 0 {
		return upload, storage.ErrInvalidSize
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	meta, err := s.readUpload(upload.ID)
	if err != nil {
		return upload, err
	}
	if upload.Key != "" && upload.Key != meta.Key {
		return upload, storage.ErrUploadNotFound
	}
	if offset > meta.Size || size > meta.Size-offset {
		return upload, storage.ErrSizeExceeded
	}

	path := filepath.Join(s.uploadsDir, meta.ID, uploadDataName)
	file, err := os.OpenFile(path, os.O_WRONLY, filePerm)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return upload, storage.ErrUploadNotFound
		}
		return upload, fmt.Errorf("filesystem storage: open upload data: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return upload, fmt.Errorf("filesystem storage: stat upload data: %w", err)
	}
	if info.Size() != offset {
		return upload, storage.ErrOffsetMismatch
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return upload, fmt.Errorf("filesystem storage: seek upload data: %w", err)
	}

	written, err := io.CopyN(file, &contextReader{ctx: ctx, reader: reader}, size)
	if err != nil {
		// A failed or interrupted chunk may leave bytes beyond the persisted
		// offset. Roll the data file back so a resume can rewrite this chunk
		// instead of failing the offset check permanently.
		if truncErr := file.Truncate(offset); truncErr != nil {
			return upload, errors.Join(
				fmt.Errorf("filesystem storage: write chunk: %w", err),
				fmt.Errorf("filesystem storage: roll back partial chunk: %w", truncErr),
			)
		}
		if errors.Is(err, io.EOF) {
			return upload, io.ErrUnexpectedEOF
		}
		return upload, fmt.Errorf("filesystem storage: write chunk: %w", err)
	}
	if written != size {
		if truncErr := file.Truncate(offset); truncErr != nil {
			return upload, errors.Join(io.ErrUnexpectedEOF, fmt.Errorf("filesystem storage: roll back partial chunk: %w", truncErr))
		}
		return upload, io.ErrUnexpectedEOF
	}

	return handleFromMeta(meta, offset+written), nil
}

// CompleteUpload verifies the declared size and atomically moves the temporary
// data into the finalized object area.
func (s *Storage) CompleteUpload(ctx context.Context, upload storage.UploadHandle) (storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	meta, err := s.readUpload(upload.ID)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if upload.Key != "" && upload.Key != meta.Key {
		return storage.ObjectInfo{}, storage.ErrUploadNotFound
	}

	uploadDir := filepath.Join(s.uploadsDir, meta.ID)
	dataPath := filepath.Join(uploadDir, uploadDataName)

	file, err := os.OpenFile(dataPath, os.O_RDWR, filePerm)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return storage.ObjectInfo{}, storage.ErrUploadNotFound
		}
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: open completed upload: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: stat completed upload: %w", err)
	}
	if info.Size() != meta.Size {
		_ = file.Close()
		return storage.ObjectInfo{}, storage.ErrIncomplete
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: sync completed upload: %w", err)
	}
	if err := file.Close(); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: close completed upload: %w", err)
	}

	targetPath := filepath.Join(s.objectsDir, filepath.FromSlash(meta.Key))
	if err := os.MkdirAll(filepath.Dir(targetPath), dirPerm); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: create object directory: %w", err)
	}
	if err := os.Rename(dataPath, targetPath); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: finalize object: %w", err)
	}
	if err := syncDir(filepath.Dir(targetPath)); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: sync object directory: %w", err)
	}
	if err := os.RemoveAll(uploadDir); err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: remove upload directory: %w", err)
	}

	object, err := os.Stat(targetPath)
	if err != nil {
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: stat finalized object: %w", err)
	}
	return objectInfo(meta.Key, object), nil
}

// AbortUpload discards an in-progress upload. Aborting a missing upload is not
// an error so cleanup retries stay idempotent.
func (s *Storage) AbortUpload(ctx context.Context, upload storage.UploadHandle) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validUploadID(upload.ID) {
		return storage.ErrUploadNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.RemoveAll(filepath.Join(s.uploadsDir, upload.ID)); err != nil {
		return fmt.Errorf("filesystem storage: abort upload: %w", err)
	}
	return nil
}

// ResumeUpload reloads persisted upload metadata after a restart.
func (s *Storage) ResumeUpload(ctx context.Context, uploadID string) (storage.UploadHandle, error) {
	if err := ctx.Err(); err != nil {
		return storage.UploadHandle{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	meta, err := s.readUpload(uploadID)
	if err != nil {
		return storage.UploadHandle{}, err
	}

	info, err := os.Stat(filepath.Join(s.uploadsDir, uploadID, uploadDataName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return storage.UploadHandle{}, storage.ErrUploadNotFound
		}
		return storage.UploadHandle{}, fmt.Errorf("filesystem storage: stat resumed upload: %w", err)
	}

	return handleFromMeta(meta, info.Size()), nil
}

// Get opens a finalized object for reading.
func (s *Storage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	path, err := s.objectPath(key)
	if err != nil {
		return nil, err
	}

	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, storage.ErrNotFound
		}
		return nil, fmt.Errorf("filesystem storage: open object: %w", err)
	}
	return file, nil
}

// GetRange opens a byte range of a finalized object. Reading past the end of the
// object returns EOF.
func (s *Storage) GetRange(ctx context.Context, key string, offset int64, length int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if offset < 0 || length < 0 {
		return nil, storage.ErrInvalidSize
	}

	path, err := s.objectPath(key)
	if err != nil {
		return nil, err
	}

	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, storage.ErrNotFound
		}
		return nil, fmt.Errorf("filesystem storage: open object range: %w", err)
	}

	return &sectionReadCloser{
		Reader: io.NewSectionReader(file, offset, length),
		closer: file,
	}, nil
}

// Delete removes a finalized object. Missing objects are ignored so cleanup can
// be retried idempotently.
func (s *Storage) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	path, err := s.objectPath(key)
	if err != nil {
		return err
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("filesystem storage: delete object: %w", err)
	}
	s.pruneEmptyParents(filepath.Dir(path))
	return nil
}

// ListObjects walks the finalized object area so the cleanup worker can find
// objects no upload session references. Keys are returned relative to the
// object root in slash form. Files that disappear mid-walk are skipped so a
// concurrent delete cannot fail the sweep.
func (s *Storage) ListObjects(ctx context.Context) ([]storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var objects []storage.ObjectInfo
	err := filepath.WalkDir(s.objectsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(s.objectsDir, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		objects = append(objects, objectInfo(filepath.ToSlash(relative), info))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("filesystem storage: list objects: %w", err)
	}
	return objects, nil
}

// Stat returns metadata for a finalized object.
func (s *Storage) Stat(ctx context.Context, key string) (storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return storage.ObjectInfo{}, err
	}

	path, err := s.objectPath(key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}

	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return storage.ObjectInfo{}, storage.ErrNotFound
		}
		return storage.ObjectInfo{}, fmt.Errorf("filesystem storage: stat object: %w", err)
	}
	return objectInfo(key, info), nil
}

func (s *Storage) objectPath(key string) (string, error) {
	if !validKey(key) {
		return "", storage.ErrInvalidKey
	}
	return filepath.Join(s.objectsDir, filepath.FromSlash(key)), nil
}

func (s *Storage) readUpload(uploadID string) (uploadMeta, error) {
	if !validUploadID(uploadID) {
		return uploadMeta{}, storage.ErrUploadNotFound
	}

	path := filepath.Join(s.uploadsDir, uploadID, uploadMetaName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return uploadMeta{}, storage.ErrUploadNotFound
		}
		return uploadMeta{}, fmt.Errorf("filesystem storage: read upload metadata: %w", err)
	}

	var meta uploadMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return uploadMeta{}, fmt.Errorf("filesystem storage: decode upload metadata: %w", err)
	}
	if meta.ID != uploadID || !validKey(meta.Key) || meta.Size < 0 {
		return uploadMeta{}, errors.New("filesystem storage: corrupt upload metadata")
	}
	return meta, nil
}

func (s *Storage) pruneEmptyParents(dir string) {
	for dir != s.objectsDir && strings.HasPrefix(dir, s.objectsDir+string(os.PathSeparator)) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

type uploadMeta struct {
	ID          string    `json:"id"`
	Key         string    `json:"key"`
	Size        int64     `json:"size"`
	ContentType string    `json:"content_type,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func writeMeta(uploadDir string, meta uploadMeta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("filesystem storage: encode upload metadata: %w", err)
	}

	tempPath := filepath.Join(uploadDir, uploadMetaName+".tmp")
	metaPath := filepath.Join(uploadDir, uploadMetaName)
	if err := os.WriteFile(tempPath, raw, filePerm); err != nil {
		return fmt.Errorf("filesystem storage: write upload metadata: %w", err)
	}
	if err := os.Rename(tempPath, metaPath); err != nil {
		return fmt.Errorf("filesystem storage: finalize upload metadata: %w", err)
	}
	return nil
}

func handleFromMeta(meta uploadMeta, offset int64) storage.UploadHandle {
	return storage.UploadHandle{
		ID:          meta.ID,
		Key:         meta.Key,
		Offset:      offset,
		Size:        meta.Size,
		ContentType: meta.ContentType,
		CreatedAt:   meta.CreatedAt,
	}
}

func objectInfo(key string, info os.FileInfo) storage.ObjectInfo {
	return storage.ObjectInfo{
		Key:     key,
		Size:    info.Size(),
		ModTime: info.ModTime().UTC(),
	}
}

func syncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

func validUploadID(uploadID string) bool {
	return storage.ValidUploadID(uploadID)
}

func validKey(key string) bool {
	return storage.ValidateObjectKey(key) == nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.reader.Read(p)
	}
}

type sectionReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *sectionReadCloser) Close() error {
	return r.closer.Close()
}
