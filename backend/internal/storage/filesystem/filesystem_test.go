package filesystem

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"clyp.app/backend/internal/storage"
)

func newTestStorage(t *testing.T) *Storage {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return s
}

func TestUploadLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_test/items/itm_test"

	handle, err := s.BeginUpload(ctx, key, storage.UploadOptions{
		Size:        11,
		ContentType: "text/plain",
	})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	if handle.Offset != 0 || handle.Size != 11 || handle.Key != key {
		t.Fatalf("BeginUpload() = %+v", handle)
	}

	handle, err = s.WriteChunk(ctx, handle, 0, strings.NewReader("hello "), 6)
	if err != nil {
		t.Fatalf("WriteChunk(first) error = %v", err)
	}
	if handle.Offset != 6 {
		t.Errorf("offset after first chunk = %d, want 6", handle.Offset)
	}

	handle, err = s.WriteChunk(ctx, handle, 6, strings.NewReader("world"), 5)
	if err != nil {
		t.Fatalf("WriteChunk(second) error = %v", err)
	}
	if handle.Offset != 11 {
		t.Errorf("offset after second chunk = %d, want 11", handle.Offset)
	}

	info, err := s.CompleteUpload(ctx, handle)
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if info.Size != 11 {
		t.Errorf("completed object size = %d, want 11", info.Size)
	}

	stat, err := s.Stat(ctx, key)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if stat.Size != 11 {
		t.Errorf("Stat().Size = %d, want 11", stat.Size)
	}

	reader, err := s.Get(ctx, key)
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

	rangeReader, err := s.GetRange(ctx, key, 6, 5)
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

	truncated, err := s.GetRange(ctx, key, 6, 100)
	if err != nil {
		t.Fatalf("GetRange(past end) error = %v", err)
	}
	truncatedContent, err := io.ReadAll(truncated)
	if err != nil {
		t.Fatalf("ReadAll(past end) error = %v", err)
	}
	if err := truncated.Close(); err != nil {
		t.Fatalf("Close(past end) error = %v", err)
	}
	if string(truncatedContent) != "world" {
		t.Errorf("GetRange(past end) content = %q, want %q", truncatedContent, "world")
	}

	uploads, err := os.ReadDir(filepath.Join(s.root, uploadsDirName))
	if err != nil {
		t.Fatalf("ReadDir(uploads) error = %v", err)
	}
	if len(uploads) != 0 {
		t.Errorf("uploads directory has %d entries after completion, want 0", len(uploads))
	}

	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := s.Stat(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat() after delete error = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Errorf("Delete() missing object error = %v, want nil", err)
	}
}

func TestResumeUploadAfterRestart(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_resume/items/itm_resume"

	started, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: 6})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	started, err = s.WriteChunk(ctx, started, 0, strings.NewReader("abc"), 3)
	if err != nil {
		t.Fatalf("WriteChunk() error = %v", err)
	}

	restarted, err := New(s.root)
	if err != nil {
		t.Fatalf("New() restart error = %v", err)
	}
	resumed, err := restarted.ResumeUpload(ctx, started.ID)
	if err != nil {
		t.Fatalf("ResumeUpload() error = %v", err)
	}
	if resumed.Offset != 3 {
		t.Errorf("resumed offset = %d, want 3", resumed.Offset)
	}

	resumed, err = restarted.WriteChunk(ctx, resumed, 3, strings.NewReader("def"), 3)
	if err != nil {
		t.Fatalf("WriteChunk(resumed) error = %v", err)
	}
	if _, err := restarted.CompleteUpload(ctx, resumed); err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
}

func TestAbortUpload(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)

	handle, err := s.BeginUpload(ctx, "shares/shr_abort/items/itm_abort", storage.UploadOptions{Size: 10})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	if err := s.AbortUpload(ctx, handle); err != nil {
		t.Fatalf("AbortUpload() error = %v", err)
	}
	if err := s.AbortUpload(ctx, handle); err != nil {
		t.Errorf("AbortUpload() repeated error = %v, want nil", err)
	}
	if _, err := s.ResumeUpload(ctx, handle.ID); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Errorf("ResumeUpload() after abort error = %v, want ErrUploadNotFound", err)
	}
	if _, err := s.WriteChunk(ctx, handle, 0, strings.NewReader("x"), 1); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Errorf("WriteChunk() after abort error = %v, want ErrUploadNotFound", err)
	}
}

func TestIncompleteUpload(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_incomplete/items/itm_incomplete"

	handle, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: 5})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	handle, err = s.WriteChunk(ctx, handle, 0, strings.NewReader("abc"), 3)
	if err != nil {
		t.Fatalf("WriteChunk() error = %v", err)
	}
	if _, err := s.CompleteUpload(ctx, handle); !errors.Is(err, storage.ErrIncomplete) {
		t.Fatalf("CompleteUpload() error = %v, want ErrIncomplete", err)
	}

	handle, err = s.ResumeUpload(ctx, handle.ID)
	if err != nil {
		t.Fatalf("ResumeUpload() error = %v", err)
	}
	if handle.Offset != 3 {
		t.Errorf("offset after incomplete completion = %d, want 3", handle.Offset)
	}
	handle, err = s.WriteChunk(ctx, handle, 3, strings.NewReader("de"), 2)
	if err != nil {
		t.Fatalf("WriteChunk(remaining) error = %v", err)
	}
	if _, err := s.CompleteUpload(ctx, handle); err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
}

func TestOffsetAndSizeValidation(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_validation/items/itm_validation"

	handle, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: 10})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	handle, err = s.WriteChunk(ctx, handle, 0, strings.NewReader("abc"), 3)
	if err != nil {
		t.Fatalf("WriteChunk() error = %v", err)
	}

	// A chunk past the gap is stored, but progress stops at the gap.
	if updated, err := s.WriteChunk(ctx, handle, 5, strings.NewReader("x"), 1); err != nil {
		t.Errorf("WriteChunk(gap offset) error = %v", err)
	} else if updated.Offset != 3 {
		t.Errorf("Offset after gap chunk = %d, want 3", updated.Offset)
	}
	if _, err := s.WriteChunk(ctx, handle, 3, strings.NewReader("12345678"), 8); !errors.Is(err, storage.ErrSizeExceeded) {
		t.Errorf("WriteChunk(too large) error = %v, want ErrSizeExceeded", err)
	}
	if _, err := s.WriteChunk(ctx, handle, 3, nil, 1); err == nil {
		t.Error("WriteChunk(nil reader) error = nil, want error")
	}
}

func TestShortChunkRollsBackAndCanBeResumed(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_short/items/itm_short"

	handle, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: 10})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	handle, err = s.WriteChunk(ctx, handle, 0, strings.NewReader("abc"), 3)
	if err != nil {
		t.Fatalf("WriteChunk() error = %v", err)
	}

	if _, err := s.WriteChunk(ctx, handle, 3, strings.NewReader("de"), 5); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("WriteChunk(short body) error = %v, want io.ErrUnexpectedEOF", err)
	}

	resumed, err := s.ResumeUpload(ctx, handle.ID)
	if err != nil {
		t.Fatalf("ResumeUpload() error = %v", err)
	}
	if resumed.Offset != 3 {
		t.Errorf("ResumeUpload().Offset = %d, want 3", resumed.Offset)
	}

	handle, err = s.WriteChunk(ctx, handle, 3, strings.NewReader("defghij"), 7)
	if err != nil {
		t.Fatalf("WriteChunk(after short body) error = %v", err)
	}
	if handle.Offset != 10 {
		t.Errorf("Offset = %d, want 10", handle.Offset)
	}
}

func TestZeroSizeUpload(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_empty/items/itm_empty"

	handle, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: 0})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}
	info, err := s.CompleteUpload(ctx, handle)
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if info.Size != 0 {
		t.Errorf("completed empty object size = %d, want 0", info.Size)
	}

	reader, err := s.Get(ctx, key)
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
	if len(content) != 0 {
		t.Errorf("empty object content length = %d, want 0", len(content))
	}
}

func TestInvalidObjectKeys(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)

	keys := []string{
		"",
		"/absolute/path",
		"a//b",
		"a/../b",
		"a/./b",
		"a\\b",
		".hidden/key",
		"trailing/",
	}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			if _, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: 1}); !errors.Is(err, storage.ErrInvalidKey) {
				t.Errorf("BeginUpload(%q) error = %v, want ErrInvalidKey", key, err)
			}
			if _, err := s.Get(ctx, key); !errors.Is(err, storage.ErrInvalidKey) {
				t.Errorf("Get(%q) error = %v, want ErrInvalidKey", key, err)
			}
		})
	}
}

func TestMissingObjects(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	const key = "shares/shr_missing/items/itm_missing"

	if _, err := s.Get(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Get() error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetRange(ctx, key, 0, 1); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("GetRange() error = %v, want ErrNotFound", err)
	}
	if _, err := s.Stat(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat() error = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Errorf("Delete() error = %v, want nil", err)
	}
	if _, err := s.GetRange(ctx, key, -1, 1); !errors.Is(err, storage.ErrInvalidSize) {
		t.Errorf("GetRange(negative) error = %v, want ErrInvalidSize", err)
	}
}

func TestCanceledContext(t *testing.T) {
	s := newTestStorage(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.BeginUpload(ctx, "shares/shr_cancel/items/itm_cancel", storage.UploadOptions{Size: 1}); !errors.Is(err, context.Canceled) {
		t.Errorf("BeginUpload() error = %v, want context.Canceled", err)
	}
}

// TestOutOfOrderChunksFinalize checks that chunks written in reverse order and
// in parallel produce the same object as an in-order upload.
func TestOutOfOrderChunksFinalize(t *testing.T) {
	ctx := context.Background()
	s := newTestStorage(t)
	key := "shares/shr_ooo/items/itm_ooo"
	content := []byte("hello world")

	handle, err := s.BeginUpload(ctx, key, storage.UploadOptions{Size: int64(len(content))})
	if err != nil {
		t.Fatalf("BeginUpload() error = %v", err)
	}

	var wg sync.WaitGroup
	for _, part := range []struct {
		offset int64
		body   string
	}{{6, "world"}, {0, "hello "}} {
		wg.Add(1)
		go func(offset int64, body string) {
			defer wg.Done()
			if _, err := s.WriteChunk(ctx, handle, offset, strings.NewReader(body), int64(len(body))); err != nil {
				t.Errorf("WriteChunk(%d) error = %v", offset, err)
			}
		}(part.offset, part.body)
	}
	wg.Wait()

	handle, err = s.ResumeUpload(ctx, handle.ID)
	if err != nil {
		t.Fatalf("ResumeUpload() error = %v", err)
	}
	if handle.Offset != int64(len(content)) {
		t.Fatalf("Offset = %d, want %d", handle.Offset, len(content))
	}
	if _, err := s.CompleteUpload(ctx, handle); err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}

	reader, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("object = %q, want %q", got, content)
	}
}
