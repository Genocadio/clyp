package web

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

type staticHandler struct {
	root fs.FS
}

func New(root fs.FS) http.Handler {
	return &staticHandler{root: root}
}

func NewDir(directory string) (http.Handler, error) {
	root := os.DirFS(directory)
	info, err := fs.Stat(root, "index.html")
	if err != nil {
		return nil, fmt.Errorf("load frontend export from %q: %w", directory, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("frontend export index in %q is not a regular file", directory)
	}
	return New(root), nil
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The installed app's share target POSTs shared files here. The service
	// worker normally handles it in the browser; a share that arrives before the
	// worker is active is sent to the send page, which asks to share again. The
	// relative Location keeps any reverse-proxy mount path such as /clyp/.
	if r.Method == http.MethodPost && path.Clean("/"+r.URL.Path) == "/share-target" {
		location := "create/?shared=failed"
		if strings.HasSuffix(r.URL.Path, "/") {
			location = "../" + location
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	requestPath := path.Clean("/" + r.URL.Path)
	if requestPath == "/v1" || strings.HasPrefix(requestPath, "/v1/") ||
		requestPath == "/healthz" || requestPath == "/readyz" || requestPath == "/metrics" {
		http.NotFound(w, r)
		return
	}

	name, status := h.resolve(strings.TrimPrefix(requestPath, "/"))
	if name == "" {
		name = "404.html"
		status = http.StatusNotFound
	}
	file, err := http.FS(h.root).Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	// The service worker and manifest must update promptly, like the runtime config.
	if name == "clyp-config.json" || name == "sw.js" || name == "site.webmanifest" || strings.HasSuffix(name, ".html") {
		w.Header().Set("Cache-Control", "no-cache")
	} else if strings.HasPrefix(name, "_next/static/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	http.ServeContent(w, r, path.Base(name), info.ModTime(), file)
}

func (h *staticHandler) resolve(requestPath string) (string, int) {
	if requestPath == "" {
		return "index.html", http.StatusOK
	}

	if path.Ext(requestPath) != "" {
		return requestPath, http.StatusOK
	}

	for _, candidate := range []string{
		path.Join(requestPath, "index.html"),
		requestPath + ".html",
	} {
		if info, err := fs.Stat(h.root, candidate); err == nil && info.Mode().IsRegular() {
			return candidate, http.StatusOK
		}
	}

	if strings.HasPrefix(requestPath, "s/") && !strings.Contains(strings.TrimPrefix(requestPath, "s/"), "/") {
		if info, err := fs.Stat(h.root, "s/index.html"); err == nil && info.Mode().IsRegular() {
			return "s/index.html", http.StatusOK
		}
	}
	if strings.HasPrefix(requestPath, "manage/") && !strings.Contains(strings.TrimPrefix(requestPath, "manage/"), "/") {
		if info, err := fs.Stat(h.root, "manage/index.html"); err == nil && info.Mode().IsRegular() {
			return "manage/index.html", http.StatusOK
		}
	}

	if info, err := fs.Stat(h.root, "404.html"); err == nil && info.Mode().IsRegular() {
		return "404.html", http.StatusNotFound
	}
	return "", http.StatusNotFound
}
