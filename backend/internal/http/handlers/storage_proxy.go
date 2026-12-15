package handlers

import (
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// NewStorageProxy returns a handler that forwards signed storage requests to
// the object storage endpoint over the internal network. The browser only
// talks to the app origin, so the bucket needs no public address, TLS
// certificate, or CORS rule. The storage server checks the signature, so an
// unsigned request is rejected there.
func NewStorageProxy(endpoint string) (http.Handler, error) {
	target, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, errors.New("storage proxy: endpoint must be an http or https URL")
	}
	target.Path = ""
	target.RawQuery = ""
	target.Fragment = ""

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// The signature is bound to the storage host, so restore it.
			pr.Out.Host = target.Host
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}
