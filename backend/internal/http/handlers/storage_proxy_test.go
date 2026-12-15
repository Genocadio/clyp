package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestStorageProxyRestoresStorageHostAndPath(t *testing.T) {
	var gotHost string
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		if r.URL.Path != "/clyp/obj_1" {
			t.Errorf("storage path = %q, want /clyp/obj_1", r.URL.Path)
		}
		if r.URL.RawQuery != "X-Amz-Signature=abc" {
			t.Errorf("storage query = %q, want the signed query", r.URL.RawQuery)
		}
		w.Header().Set("Content-Length", "5")
		_, _ = w.Write([]byte("hello"))
	}))
	defer storage.Close()
	storageURL, err := url.Parse(storage.URL)
	if err != nil {
		t.Fatalf("parse storage URL: %v", err)
	}

	proxy, err := NewStorageProxy(storage.URL)
	if err != nil {
		t.Fatalf("NewStorageProxy() error = %v", err)
	}

	request := httptest.NewRequest(http.MethodGet, "/clyp/obj_1?X-Amz-Signature=abc", nil)
	request.Host = "clyp.app"
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	if response.Body.String() != "hello" {
		t.Fatalf("body = %q, want hello", response.Body.String())
	}
	if gotHost != storageURL.Host {
		t.Fatalf("storage Host = %q, want %q", gotHost, storageURL.Host)
	}

	post := httptest.NewRequest(http.MethodPut, "/clyp/obj_1?X-Amz-Signature=abc", nil)
	postResponse := httptest.NewRecorder()
	proxy.ServeHTTP(postResponse, post)
	if postResponse.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT status = %d, want 405", postResponse.Code)
	}
}
