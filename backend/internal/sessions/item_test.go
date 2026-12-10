package sessions

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNewFileItem(t *testing.T) {
	now := testNow()
	item, err := NewFileItem("shr_test", "report.pdf", "application/pdf", "shares/shr_test/items/itm_test", 1024, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	if item.Kind != ItemKindFile {
		t.Errorf("Kind = %q, want %q", item.Kind, ItemKindFile)
	}
	if item.Size != 1024 {
		t.Errorf("Size = %d, want 1024", item.Size)
	}
	if err := item.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
}

func TestNewTextItem(t *testing.T) {
	now := testNow()
	item, err := NewTextItem("shr_test", "note.txt", "héllo", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if item.Size != int64(len("héllo")) {
		t.Errorf("Size = %d, want UTF-8 byte length %d", item.Size, len("héllo"))
	}
	if item.ContentType != "text/plain; charset=utf-8" {
		t.Errorf("ContentType = %q", item.ContentType)
	}
	if err := item.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
}

func TestItemValidate(t *testing.T) {
	now := testNow()
	valid := Item{
		ID:        "itm_test",
		ShareID:   "shr_test",
		Kind:      ItemKindText,
		Text:      "hello",
		Size:      5,
		CreatedAt: now,
	}

	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*Item)
	}{
		{name: "missing id", mutate: func(i *Item) { i.ID = "" }},
		{name: "missing share id", mutate: func(i *Item) { i.ShareID = "" }},
		{name: "unknown kind", mutate: func(i *Item) { i.Kind = "binary" }},
		{name: "negative size", mutate: func(i *Item) { i.Size = -1 }},
		{name: "text with storage key", mutate: func(i *Item) { i.StorageKey = "objects/x" }},
		{name: "text size mismatch", mutate: func(i *Item) { i.Size = 9 }},
		{name: "empty text", mutate: func(i *Item) { i.Text = ""; i.Size = 0 }},
		{name: "missing created at", mutate: func(i *Item) { i.CreatedAt = time.Time{} }},
		{name: "long name", mutate: func(i *Item) { i.Name = strings.Repeat("a", 256) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := valid
			tt.mutate(&item)
			if err := item.Validate(); !errors.Is(err, ErrInvalidItem) {
				t.Errorf("Validate() error = %v, want ErrInvalidItem", err)
			}
		})
	}
}

func TestFileItemValidation(t *testing.T) {
	now := testNow()
	item := Item{
		ID:         "itm_test",
		ShareID:    "shr_test",
		Kind:       ItemKindFile,
		Name:       "file.txt",
		StorageKey: "shares/shr_test/items/itm_test",
		Size:       10,
		CreatedAt:  now,
	}

	if err := item.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	missingName := item
	missingName.Name = ""
	if err := missingName.Validate(); !errors.Is(err, ErrInvalidItem) {
		t.Errorf("Validate(missing name) error = %v, want ErrInvalidItem", err)
	}

	missingKey := item
	missingKey.StorageKey = ""
	if err := missingKey.Validate(); !errors.Is(err, ErrInvalidItem) {
		t.Errorf("Validate(missing key) error = %v, want ErrInvalidItem", err)
	}

	inlineText := item
	inlineText.Text = "hello"
	if err := inlineText.Validate(); !errors.Is(err, ErrInvalidItem) {
		t.Errorf("Validate(file with text) error = %v, want ErrInvalidItem", err)
	}
}
