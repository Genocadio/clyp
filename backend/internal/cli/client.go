// Package cli implements the `clyp send` and `clyp get` terminal subcommands,
// speaking Clyp's /v1 HTTP API with full CLYPENC1 zero-knowledge E2EE parity.
package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const uploadChunkBytes = 8 * 1024 * 1024 // 8 MiB streaming chunks

// APIError represents an error returned by the Clyp HTTP API.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("server error (%d %s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("server error (%d)", e.Status)
}

type Client struct {
	baseURL    string
	httpClient *http.Client
}

// NewHTTPClient builds an HTTP client suitable for long-running streaming
// transfers. When insecure is true, TLS certificate verification is disabled so
// the CLI can talk to local-mode self-signed LAN servers (e.g. https://clyp.local).
func NewHTTPClient(insecure bool) *http.Client {
	if !insecure {
		return &http.Client{Timeout: 0}
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	var transport *http.Transport
	if ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig.InsecureSkipVerify = true
	return &http.Client{Transport: transport, Timeout: 0}
}

func NewClient(baseURL string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = NewHTTPClient(false)
	}
	return &Client{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: httpClient,
	}
}

func (c *Client) BaseURL() string {
	return c.baseURL
}

func (c *Client) doJSON(ctx context.Context, method, path, token string, reqBody any, out any) error {
	var body io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeAPIError(resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func decodeAPIError(resp *http.Response) error {
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	_ = json.Unmarshal(raw, &envelope)
	return &APIError{
		Status:  resp.StatusCode,
		Code:    envelope.Error.Code,
		Message: envelope.Error.Message,
	}
}

type ShareInfo struct {
	ID        string     `json:"id"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type CreatedShare struct {
	Share           ShareInfo `json:"share"`
	ManagementToken string    `json:"management_token"`
}

func (c *Client) CreateShare(ctx context.Context, lifetimeSeconds int64) (CreatedShare, error) {
	req := map[string]any{
		"require_approval": false,
	}
	if lifetimeSeconds > 0 {
		req["lifetime_seconds"] = lifetimeSeconds
	}
	var out CreatedShare
	err := c.doJSON(ctx, http.MethodPost, "/v1/shares", "", req, &out)
	return out, err
}

func (c *Client) SetSharePIN(ctx context.Context, shareID, token, pin string) error {
	return c.doJSON(ctx, http.MethodPatch, "/v1/shares/"+url.PathEscape(shareID), token, map[string]any{
		"pin": pin,
	}, nil)
}

func (c *Client) AddTextItem(ctx context.Context, shareID, token, name, text string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/shares/"+url.PathEscape(shareID)+"/items", token, map[string]string{
		"name": name,
		"text": text,
	}, nil)
}

type UploadInfo struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
}

func (c *Client) CreateUpload(ctx context.Context, shareID, token, name string, size int64, contentType string) (UploadInfo, error) {
	var resp struct {
		Upload UploadInfo `json:"upload"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/shares/"+url.PathEscape(shareID)+"/uploads", token, map[string]any{
		"name":         name,
		"size":         size,
		"content_type": contentType,
	}, &resp)
	return resp.Upload, err
}

func (c *Client) GetUpload(ctx context.Context, uploadID, token string) (UploadInfo, error) {
	var resp struct {
		Upload UploadInfo `json:"upload"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/uploads/"+url.PathEscape(uploadID), token, nil, &resp)
	return resp.Upload, err
}

func (c *Client) AppendUploadChunk(ctx context.Context, uploadID, token string, offset int64, chunk []byte) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, c.baseURL+"/v1/uploads/"+url.PathEscape(uploadID), bytes.NewReader(chunk))
	if err != nil {
		return 0, err
	}
	req.ContentLength = int64(len(chunk))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, decodeAPIError(resp)
	}
	nextOffset, _ := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
	return nextOffset, nil
}

func (c *Client) CompleteUpload(ctx context.Context, uploadID, token, sha256Hex string) error {
	var body any
	if sha256Hex != "" {
		body = map[string]string{"sha256": sha256Hex}
	}
	return c.doJSON(ctx, http.MethodPost, "/v1/uploads/"+url.PathEscape(uploadID)+"/complete", token, body, nil)
}

type AccessCode struct {
	ShareID   string    `json:"share_id"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (c *Client) IssueAccessCode(ctx context.Context, token string) (AccessCode, error) {
	var out AccessCode
	err := c.doJSON(ctx, http.MethodPost, "/v1/access/codes", token, map[string]any{
		"require_approval": false,
	}, &out)
	return out, err
}

type ResolveResult struct {
	ShareID          string `json:"share_id"`
	ShareStatus      string `json:"share_status"`
	RequiresPIN      bool   `json:"requires_pin"`
	RequiresApproval bool   `json:"requires_approval"`
}

func (c *Client) ResolveCode(ctx context.Context, code string) (ResolveResult, error) {
	var out ResolveResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/access/resolve", "", map[string]string{"code": code}, &out)
	return out, err
}

type ClaimResult struct {
	ShareID         string `json:"share_id"`
	CapabilityToken string `json:"capability_token"`
}

func (c *Client) ClaimAccess(ctx context.Context, code, pin string) (ClaimResult, error) {
	payload := map[string]string{"code": code}
	if pin != "" {
		payload["pin"] = pin
	}
	var out ClaimResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/access/claim", "", payload, &out)
	return out, err
}

type ShareItem struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

func (c *Client) ListRecipientItems(ctx context.Context, token string) ([]ShareItem, error) {
	var out struct {
		Items []ShareItem `json:"items"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/access/items", token, nil, &out)
	return out.Items, err
}

type DownloadClaim struct {
	Lease struct {
		ID string `json:"id"`
	} `json:"lease"`
	DownloadURL string `json:"download_url"`
}

func (c *Client) ClaimDownload(ctx context.Context, itemID, token string) (DownloadClaim, error) {
	var out DownloadClaim
	err := c.doJSON(ctx, http.MethodPost, "/v1/items/"+url.PathEscape(itemID)+"/download-claims", token, nil, &out)
	return out, err
}

func (c *Client) OpenDownload(ctx context.Context, downloadURL, token string) (*http.Response, error) {
	target := downloadURL
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		if !strings.HasPrefix(target, "/") {
			target = "/" + target
		}
		target = c.baseURL + target
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, decodeAPIError(resp)
	}
	return resp, nil
}

func (c *Client) CompleteLease(ctx context.Context, leaseID, token string, bytesReceived int64) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/downloads/"+url.PathEscape(leaseID)+"/complete", token, map[string]int64{
		"bytes_received": bytesReceived,
	}, nil)
}

func (c *Client) ReleaseLease(ctx context.Context, leaseID, token string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/downloads/"+url.PathEscape(leaseID), token, nil, nil)
}

// DefaultServer returns CLYP_SERVER if set, otherwise http://127.0.0.1:8080.
func DefaultServer(getenv func(string) string) string {
	if v := strings.TrimSpace(getenv("CLYP_SERVER")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "http://127.0.0.1:8080"
}

// errUsage signals invalid CLI arguments.
var errUsage = errors.New("usage error")

func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

type progressReporter struct {
	w         io.Writer
	label     string
	total     int64
	startedAt time.Time
	lastEmit  time.Time
	printed   bool
}

func newProgressReporter(w io.Writer, label string, total int64) *progressReporter {
	return &progressReporter{
		w:         w,
		label:     label,
		total:     total,
		startedAt: time.Now(),
	}
}

func (p *progressReporter) Update(done int64) {
	if p == nil || p.w == nil || p.total <= 0 {
		return
	}
	now := time.Now()
	if p.printed && now.Sub(p.lastEmit) < 200*time.Millisecond && done < p.total {
		return
	}
	p.lastEmit = now
	p.printed = true
	pct := float64(done) * 100 / float64(p.total)
	if pct > 100 {
		pct = 100
	}
	elapsed := now.Sub(p.startedAt).Seconds()
	rate := ""
	if elapsed > 0.05 && done > 0 {
		rate = fmt.Sprintf(" (%s/s)", formatBytes(int64(float64(done)/elapsed)))
	}
	fmt.Fprintf(p.w, "\r%s: %s / %s (%.0f%%)%s", p.label, formatBytes(done), formatBytes(p.total), pct, rate)
}

func (p *progressReporter) Done(done int64) {
	if p == nil || p.w == nil {
		return
	}
	if p.printed {
		p.Update(done)
		fmt.Fprintln(p.w)
	}
}

type progressReader struct {
	r    io.Reader
	prog *progressReporter
	read int64
}

func (pr *progressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.read += int64(n)
		pr.prog.Update(pr.read)
	}
	return n, err
}
