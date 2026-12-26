package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStaticExportRoutes(t *testing.T) {
	handler := New(fstest.MapFS{
		"index.html":          {Data: []byte("home")},
		"receive/index.html":  {Data: []byte("receive")},
		"s/index.html":        {Data: []byte("share shell")},
		"manage/index.html":   {Data: []byte("manage shell")},
		"404.html":            {Data: []byte("not found")},
		"clyp-config.json":    {Data: []byte(`{"apiBasePath":""}`)},
		"_next/static/app.js": {Data: []byte("asset")},
		"sw.js":               {Data: []byte("worker")},
		"site.webmanifest":    {Data: []byte("{}")},
	})
	tests := []struct {
		path   string
		status int
		body   string
		cache  string
	}{
		{path: "/", status: http.StatusOK, body: "home", cache: "no-cache"},
		{path: "/receive/", status: http.StatusOK, body: "receive", cache: "no-cache"},
		{path: "/s/shr_abcdefghijkl", status: http.StatusOK, body: "share shell", cache: "no-cache"},
		{path: "/manage/shr_abcdefghijkl", status: http.StatusOK, body: "manage shell", cache: "no-cache"},
		{path: "/clyp-config.json", status: http.StatusOK, body: `{"apiBasePath":""}`, cache: "no-cache"},
		{path: "/sw.js", status: http.StatusOK, body: "worker", cache: "no-cache"},
		{path: "/site.webmanifest", status: http.StatusOK, body: "{}", cache: "no-cache"},
		{path: "/_next/static/app.js", status: http.StatusOK, body: "asset", cache: "public, max-age=31536000, immutable"},
		{path: "/missing", status: http.StatusNotFound, body: "not found", cache: "no-cache"},
		{path: "/v1/missing", status: http.StatusNotFound},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
			if !strings.Contains(response.Body.String(), test.body) {
				t.Errorf("body %q does not contain %q", response.Body.String(), test.body)
			}
			if got := response.Header().Get("Cache-Control"); got != test.cache {
				t.Errorf("Cache-Control = %q, want %q", got, test.cache)
			}
		})
	}
}

func TestStaticExportRejectsUnsupportedMethods(t *testing.T) {
	handler := New(fstest.MapFS{"index.html": {Data: []byte("home")}})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
	if got := response.Header().Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q, want GET, HEAD", got)
	}
}

func TestStaticExportRedirectsShareTargetWithoutServiceWorker(t *testing.T) {
	handler := New(fstest.MapFS{"index.html": {Data: []byte("home")}})
	// Both resolve to <mount>/create/ in the browser.
	for target, want := range map[string]string{
		"/share-target/": "../create/?shared=failed",
		"/share-target":  "create/?shared=failed",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, target, nil))
		if response.Code != http.StatusSeeOther {
			t.Fatalf("%s: status = %d, want %d", target, response.Code, http.StatusSeeOther)
		}
		if got := response.Header().Get("Location"); got != want {
			t.Errorf("%s: Location = %q, want %q", target, got, want)
		}
	}
}
