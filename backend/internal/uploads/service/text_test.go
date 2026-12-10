package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/uploads/service"
)

func TestCreateTextItemActivatesShare(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	share := f.createShare(t, 0)

	result, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: "hello note"})
	if err != nil {
		t.Fatalf("CreateText() error = %v", err)
	}
	if result.Item.Kind != sessions.ItemKindText {
		t.Errorf("item kind = %q, want %q", result.Item.Kind, sessions.ItemKindText)
	}
	if result.Item.Text != "hello note" {
		t.Errorf("item text = %q, want %q", result.Item.Text, "hello note")
	}
	if result.Item.Size != int64(len("hello note")) {
		t.Errorf("item size = %d, want %d", result.Item.Size, len("hello note"))
	}
	if result.Item.ContentType != "text/plain; charset=utf-8" {
		t.Errorf("content type = %q, want a text content type", result.Item.ContentType)
	}
	if result.Item.Name != "note.txt" {
		t.Errorf("item name = %q, want the default note name", result.Item.Name)
	}
	if result.Share.Status != sessions.StatusActive {
		t.Errorf("share status = %q, want %q", result.Share.Status, sessions.StatusActive)
	}
	if result.Share.ExpiresAt == nil {
		t.Error("share has no expiry after activation")
	}

	// A named note keeps the caller's filename.
	named, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Name: "readme.md", Text: "docs"})
	if err != nil {
		t.Fatalf("CreateText(named) error = %v", err)
	}
	if named.Item.Name != "readme.md" {
		t.Errorf("item name = %q, want readme.md", named.Item.Name)
	}

	stored, err := f.store.Items().ListByShare(ctx, share.Share.ID)
	if err != nil {
		t.Fatalf("ListByShare() error = %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored items = %d, want 2", len(stored))
	}
	for _, item := range stored {
		if item.Kind != sessions.ItemKindText || item.Text == "" {
			t.Errorf("stored item = %+v, want inline text", item)
		}
	}
}

func TestCreateTextCountsAgainstShareQuota(t *testing.T) {
	ctx := context.Background()

	limits := func(files int, shareSize int64) service.Limits {
		return service.Limits{
			DefaultLifetime:      2 * time.Hour,
			MaxLifetime:          24 * time.Hour,
			MaxFileSize:          1 << 20,
			MaxShareSize:         shareSize,
			MaxFilesPerShare:     files,
			MaxConcurrentUploads: 5,
		}
	}

	t.Run("file count", func(t *testing.T) {
		f := newFixtureWith(t, limits(2, 1<<20))
		share := f.createShare(t, 0)

		if _, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: "one"}); err != nil {
			t.Fatalf("CreateText(first) error = %v", err)
		}
		if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "a.bin", Size: 1}); err != nil {
			t.Fatalf("Create(upload) error = %v", err)
		}
		if _, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: "two"}); !errors.Is(err, service.ErrTooManyFiles) {
			t.Errorf("CreateText(over the file limit) error = %v, want ErrTooManyFiles", err)
		}
	})

	t.Run("share size", func(t *testing.T) {
		f := newFixtureWith(t, limits(10, 10))
		share := f.createShare(t, 0)

		if _, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: "0123456789"}); err != nil {
			t.Fatalf("CreateText(fills the quota) error = %v", err)
		}
		if _, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: "x"}); !errors.Is(err, service.ErrShareQuotaExceeded) {
			t.Errorf("CreateText(over the size quota) error = %v, want ErrShareQuotaExceeded", err)
		}
	})
}

func TestCreateTextRejectsInvalidInput(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	share := f.createShare(t, 0)

	if _, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: "   "}); !errors.Is(err, service.ErrInvalidText) {
		t.Errorf("CreateText(blank) error = %v, want ErrInvalidText", err)
	}

	oversized := strings.Repeat("a", (1<<20)+1)
	if _, err := f.uploads.CreateText(ctx, share.Share.ID, service.TextInput{Text: oversized}); !errors.Is(err, service.ErrFileTooLarge) {
		t.Errorf("CreateText(oversized) error = %v, want ErrFileTooLarge", err)
	}

	items, err := f.store.Items().ListByShare(ctx, share.Share.ID)
	if err != nil {
		t.Fatalf("ListByShare() error = %v", err)
	}
	if len(items) != 0 {
		t.Errorf("stored items = %d, want none after rejected input", len(items))
	}
}

func TestCreateTextRejectsSharePastUploadWindow(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	f.now = f.now.Add(2 * time.Hour)

	if _, err := f.uploads.CreateText(context.Background(), share.Share.ID, service.TextInput{Text: "late"}); !errors.Is(err, service.ErrUploadWindowClosed) {
		t.Errorf("CreateText(past the window) error = %v, want ErrUploadWindowClosed", err)
	}
}
