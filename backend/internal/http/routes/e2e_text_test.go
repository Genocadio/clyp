package routes_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestTextShareFlow proves an inline text item can be created through the API,
// lists beside file items, and downloads under a recipient lease like a file.
func TestTextShareFlow(t *testing.T) {
	server := newStack(t)
	content := "hello text"

	status, created := callJSON(t, server, http.MethodPost, "/v1/shares", "", map[string]any{"lifetime_seconds": 3600})
	if status != http.StatusCreated {
		t.Fatalf("create share status = %d, want %d", status, http.StatusCreated)
	}
	shareID := stringField(t, objectField(t, created, "share"), "id")
	managementToken := stringField(t, created, "management_token")

	// 1. Add inline text; the share activates without an upload.
	status, createdItem := callJSON(t, server, http.MethodPost, "/v1/shares/"+shareID+"/items", managementToken, map[string]any{
		"name": "note.txt",
		"text": content,
	})
	if status != http.StatusCreated {
		t.Fatalf("create text item status = %d, want %d", status, http.StatusCreated)
	}
	item := objectField(t, createdItem, "item")
	itemID := stringField(t, item, "id")
	if kind := stringField(t, item, "kind"); kind != "text" {
		t.Fatalf("item kind = %q, want text", kind)
	}
	if size, ok := item["size"].(float64); !ok || int64(size) != int64(len(content)) {
		t.Fatalf("item size = %#v, want %d", item["size"], len(content))
	}
	if shareStatus := stringField(t, objectField(t, createdItem, "share"), "status"); shareStatus != "ACTIVE" {
		t.Fatalf("share status = %q, want ACTIVE", shareStatus)
	}

	// 2. It lists like any other item.
	status, listed := callJSON(t, server, http.MethodGet, "/v1/shares/"+shareID+"/items", managementToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list items status = %d, want %d", status, http.StatusOK)
	}
	items, ok := listed["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("items = %#v, want one item", listed["items"])
	}
	listedItem, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("listed item = %#v, want an object", items[0])
	}
	if got := stringField(t, listedItem, "id"); got != itemID {
		t.Fatalf("listed item id = %q, want %q", got, itemID)
	}

	// 3. A recipient claims access and reserves a download.
	status, issued := callJSON(t, server, http.MethodPost, "/v1/access/codes", managementToken, nil)
	if status != http.StatusCreated {
		t.Fatalf("issue code status = %d, want %d", status, http.StatusCreated)
	}
	code := stringField(t, issued, "code")

	status, requested := callJSON(t, server, http.MethodPost, "/v1/access/requests", "", map[string]any{"code": code})
	if status != http.StatusCreated {
		t.Fatalf("create access request status = %d, want %d", status, http.StatusCreated)
	}
	requestID := stringField(t, objectField(t, requested, "request"), "id")

	status, _ = callJSON(t, server, http.MethodPost, "/v1/access/requests/"+requestID+"/approve", managementToken, nil)
	if status != http.StatusOK {
		t.Fatalf("approve status = %d, want %d", status, http.StatusOK)
	}

	status, claimed := callJSON(t, server, http.MethodPost, "/v1/access/claim", "", map[string]any{"code": code})
	if status != http.StatusOK {
		t.Fatalf("claim status = %d, want %d", status, http.StatusOK)
	}
	recipientToken := stringField(t, claimed, "capability_token")

	status, leasePayload := callJSON(t, server, http.MethodPost, "/v1/items/"+itemID+"/download-claims", recipientToken, nil)
	if status != http.StatusCreated {
		t.Fatalf("claim download status = %d, want %d", status, http.StatusCreated)
	}
	leaseID := stringField(t, objectField(t, leasePayload, "lease"), "id")

	// 4. The download streams the stored text with a text content type.
	request, err := http.NewRequest(http.MethodGet, server.URL+"/v1/downloads/"+leaseID, nil)
	if err != nil {
		t.Fatalf("NewRequest(download) error = %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+recipientToken)

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET download: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatalf("read download body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if string(body) != content {
		t.Errorf("download body = %q, want %q", string(body), content)
	}
	if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("Content-Type = %q, want a text content type", got)
	}
	if got := response.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
		t.Errorf("Content-Disposition = %q, want an attachment disposition", got)
	}

	// 5. Completing the lease records the download.
	status, finished := callJSON(t, server, http.MethodPost, "/v1/downloads/"+leaseID+"/complete", recipientToken, nil)
	if status != http.StatusOK {
		t.Fatalf("complete download status = %d, want %d", status, http.StatusOK)
	}
	if leaseStatus := stringField(t, objectField(t, finished, "lease"), "status"); leaseStatus != "COMPLETED" {
		t.Fatalf("lease status = %q, want COMPLETED", leaseStatus)
	}
}
