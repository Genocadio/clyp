package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/sessions"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

type stubTextCreator struct {
	result uploadservice.TextResult
	err    error
	called bool
}

func (c *stubTextCreator) CreateText(context.Context, string, uploadservice.TextInput) (uploadservice.TextResult, error) {
	c.called = true
	return c.result, c.err
}

func postTextItem(t *testing.T, creator *stubTextCreator, body string) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, "/v1/shares/shr_1/items", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	CreateTextItem(creator)(recorder, request)
	return recorder
}

func TestCreateTextItemReturnsCreatedItem(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	creator := &stubTextCreator{result: uploadservice.TextResult{
		Item: sessions.Item{
			ID:          "itm_1",
			ShareID:     "shr_1",
			Kind:        sessions.ItemKindText,
			Name:        "note.txt",
			ContentType: "text/plain; charset=utf-8",
			Size:        5,
			Text:        "hello",
			CreatedAt:   now,
		},
		Share: sessions.Share{ID: "shr_1", Status: sessions.StatusActive, CreatedAt: now, UpdatedAt: now},
	}}

	recorder := postTextItem(t, creator, `{"name":"note.txt","text":"hello"}`)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusCreated)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `"kind":"text"`) {
		t.Errorf("body = %s, want a text item", body)
	}
	if !strings.Contains(body, `"status":"ACTIVE"`) {
		t.Errorf("body = %s, want the activated share", body)
	}
}

func TestCreateTextItemRejectsEmptyText(t *testing.T) {
	creator := &stubTextCreator{}
	recorder := postTextItem(t, creator, `{"name":"note.txt","text":"   "}`)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	if body := recorder.Body.String(); !strings.Contains(body, "invalid_text") {
		t.Errorf("body = %s, want invalid_text", body)
	}
	if creator.called {
		t.Error("service was called for an empty text body")
	}
}

func TestCreateTextItemMapsQuotaErrors(t *testing.T) {
	creator := &stubTextCreator{err: uploadservice.ErrTooManyFiles}
	recorder := postTextItem(t, creator, `{"text":"hello"}`)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusConflict)
	}
	if body := recorder.Body.String(); !strings.Contains(body, "file_limit_reached") {
		t.Errorf("body = %s, want file_limit_reached", body)
	}
}
