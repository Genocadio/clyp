package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"clyp.app/backend/internal/lan"
	"clyp.app/backend/internal/sharee2ee"
)

const maxChunkRetries = 3

// RunSend implements `clyp send [flags] <file>...` using os.Stdin for `-`.
func RunSend(ctx context.Context, args []string, stdout, stderr io.Writer, httpClient *http.Client) error {
	return RunSendWithStdin(ctx, args, os.Stdin, stdout, stderr, httpClient)
}

// RunSendWithStdin implements `clyp send [flags] <file>...`, accepting `-` to
// stream a file from stdin (named via --name).
func RunSendWithStdin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, httpClient *http.Client) error {
	fs := flag.NewFlagSet("clyp send", flag.ContinueOnError)
	fs.SetOutput(stderr)

	server := fs.String("server", DefaultServer(os.Getenv), "Clyp server base URL (or CLYP_SERVER)")
	e2ee := fs.Bool("e2ee", true, "encrypt files and notes end-to-end (key stays in #k= fragment)")
	plain := fs.Bool("plain", false, "disable end-to-end encryption")
	insecure := fs.Bool("insecure", false, "skip TLS certificate verification (for self-signed LAN HTTPS)")
	pin := fs.String("pin", "", "optional PIN required to claim the share")
	ttl := fs.Duration("ttl", time.Hour, "share lifetime (e.g. 30m, 2h, 24h)")
	stdinName := fs.String("name", "stdin.bin", "filename to use when sending from stdin (-)")
	text := fs.String("text", "", "optional text note to include in the share")
	textName := fs.String("text-name", "note.txt", "title for --text note")
	showQR := fs.Bool("qr", false, "print a terminal QR code for the share link")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: clyp send [flags] <file|- >...")
		fmt.Fprintln(stderr, "\nUploads one or more files, stdin (`-`), and/or a --text note to a Clyp server.")
		fmt.Fprintln(stderr, "By default, uploads are end-to-end encrypted (CLYPENC1) with the key kept in #k=.")
		fmt.Fprintln(stderr, "\nFlags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	filePaths := fs.Args()
	if len(filePaths) == 0 && strings.TrimSpace(*text) == "" {
		fs.Usage()
		return fmt.Errorf("%w: provide at least one file path, `-` for stdin, or --text", errUsage)
	}
	if *ttl <= 0 {
		return fmt.Errorf("%w: --ttl must be positive", errUsage)
	}

	useE2EE := *e2ee && !*plain
	var shareKey string
	if useE2EE {
		var err error
		shareKey, err = sharee2ee.GenerateKey()
		if err != nil {
			return fmt.Errorf("generate encryption key: %w", err)
		}
	}

	// Validate all input files upfront (and spool stdin `-` once) before creating a share.
	type fileSpec struct {
		path        string
		name        string
		size        int64
		contentType string
	}
	var tempPaths []string
	defer func() {
		for _, p := range tempPaths {
			_ = os.Remove(p)
		}
	}()

	specs := make([]fileSpec, 0, len(filePaths))
	stdinUsed := false
	for _, p := range filePaths {
		if p == "-" {
			if stdinUsed {
				return fmt.Errorf("%w: `-` (stdin) may only be specified once", errUsage)
			}
			stdinUsed = true
			tmp, err := os.CreateTemp("", "clyp-stdin-*")
			if err != nil {
				return fmt.Errorf("spool stdin: %w", err)
			}
			tempPaths = append(tempPaths, tmp.Name())
			written, copyErr := io.Copy(tmp, stdin)
			closeErr := tmp.Close()
			if copyErr != nil {
				return fmt.Errorf("read stdin: %w", copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close stdin spool: %w", closeErr)
			}
			name := safeFilename(*stdinName)
			ct := mime.TypeByExtension(filepath.Ext(name))
			if ct == "" {
				ct = "application/octet-stream"
			}
			specs = append(specs, fileSpec{
				path:        tmp.Name(),
				name:        name,
				size:        written,
				contentType: ct,
			})
			continue
		}

		info, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("stat %q: %w", p, err)
		}
		if info.IsDir() {
			return fmt.Errorf("%q is a directory; archive it first or pass individual files", p)
		}
		ct := mime.TypeByExtension(filepath.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		specs = append(specs, fileSpec{
			path:        p,
			name:        filepath.Base(p),
			size:        info.Size(),
			contentType: ct,
		})
	}

	if httpClient == nil {
		httpClient = NewHTTPClient(*insecure)
	}
	client := NewClient(*server, httpClient)
	created, err := client.CreateShare(ctx, int64(ttl.Seconds()))
	if err != nil {
		return fmt.Errorf("create share: %w", err)
	}
	if strings.TrimSpace(*pin) != "" {
		if err := client.SetSharePIN(ctx, created.Share.ID, created.ManagementToken, strings.TrimSpace(*pin)); err != nil {
			return fmt.Errorf("set share PIN: %w", err)
		}
	}

	for idx, spec := range specs {
		if err := uploadSingleFile(ctx, client, created.Share.ID, created.ManagementToken, idx, spec.path, spec.name, spec.size, spec.contentType, shareKey, stderr); err != nil {
			return err
		}
	}

	if strings.TrimSpace(*text) != "" {
		noteName := strings.TrimSpace(*textName)
		if noteName == "" {
			noteName = "note.txt"
		}
		notePayload := *text
		uploadNoteName := noteName
		if useE2EE {
			sealed, err := sharee2ee.SealText(shareKey, sharee2ee.Note{Name: noteName, Text: *text}, nil)
			if err != nil {
				return fmt.Errorf("encrypt text note: %w", err)
			}
			notePayload = sealed
			uploadNoteName = "Encrypted note"
		}
		if err := client.AddTextItem(ctx, created.Share.ID, created.ManagementToken, uploadNoteName, notePayload); err != nil {
			return fmt.Errorf("add text note: %w", err)
		}
	}

	issued, err := client.IssueAccessCode(ctx, created.ManagementToken)
	if err != nil {
		return fmt.Errorf("issue access code: %w", err)
	}

	shareURL := buildCLIShareURL(client.BaseURL(), created.Share.ID, issued.Code, shareKey)
	fmt.Fprintf(stdout, "Share link:  %s\n", shareURL)
	fmt.Fprintf(stdout, "Access code: %s\n", formatCode(issued.Code))
	if useE2EE {
		fmt.Fprintf(stdout, "Encryption:  End-to-end encrypted (key stays in #k= fragment, never sent to server)\n")
	} else {
		fmt.Fprintf(stdout, "Encryption:  Plain (--plain)\n")
	}
	if strings.TrimSpace(*pin) != "" {
		fmt.Fprintf(stdout, "PIN:         Required\n")
	}
	fmt.Fprintf(stdout, "Receive via: clyp get %q\n", shareURL)

	if *showQR {
		qr, err := lan.EncodeQR(shareURL)
		if err != nil {
			fmt.Fprintf(stderr, "note: share link too long for compact terminal QR (%v)\n", err)
		} else {
			fmt.Fprint(stdout, "\n"+qr.Terminal())
		}
	}
	return nil
}

func isRetryableChunkError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusConflict || apiErr.Status == http.StatusTooManyRequests || apiErr.Status >= 500
	}
	return true
}

func appendChunkWithRetry(ctx context.Context, client *Client, uploadID, token string, offset int64, chunk []byte) (int64, error) {
	var lastErr error
	chunkEnd := offset + int64(len(chunk))
	for attempt := 0; attempt <= maxChunkRetries; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt) * 250 * time.Millisecond
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(delay):
			}
			// Re-check server offset in case the previous attempt succeeded before the response arrived.
			if info, err := client.GetUpload(ctx, uploadID, token); err == nil {
				if info.Offset >= chunkEnd {
					return info.Offset, nil
				}
				if info.Offset > offset && info.Offset < chunkEnd {
					trim := info.Offset - offset
					offset = info.Offset
					chunk = chunk[trim:]
				}
			}
		}
		nextOffset, err := client.AppendUploadChunk(ctx, uploadID, token, offset, chunk)
		if err == nil {
			return nextOffset, nil
		}
		lastErr = err
		if !isRetryableChunkError(err) {
			return 0, err
		}
	}
	return 0, lastErr
}

func uploadSingleFile(
	ctx context.Context,
	client *Client,
	shareID, token string,
	index int,
	path, name string,
	plainSize int64,
	contentType, shareKey string,
	stderr io.Writer,
) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %q: %w", path, err)
	}
	defer f.Close()

	var reader io.Reader = f
	uploadSize := plainSize
	uploadName := name
	uploadContentType := contentType

	if shareKey != "" {
		enc, err := sharee2ee.NewEncryptReader(f, sharee2ee.FileMeta{
			Name:        name,
			ContentType: contentType,
			Size:        plainSize,
		}, shareKey, nil)
		if err != nil {
			return fmt.Errorf("prepare encryption for %q: %w", name, err)
		}
		reader = enc
		uploadSize = enc.CipherSize()
		uploadName = sharee2ee.ObfuscatedUploadName(index)
		uploadContentType = "application/octet-stream"
	}

	upload, err := client.CreateUpload(ctx, shareID, token, uploadName, uploadSize, uploadContentType)
	if err != nil {
		return fmt.Errorf("create upload for %q: %w", name, err)
	}

	progress := newProgressReporter(stderr, "uploading "+name, uploadSize)
	hasher := sha256.New()
	buf := make([]byte, uploadChunkBytes)
	var offset int64
	for offset < uploadSize {
		want := int(min(int64(len(buf)), uploadSize-offset))
		n, readErr := io.ReadFull(reader, buf[:want])
		if n > 0 {
			chunk := buf[:n]
			_, _ = hasher.Write(chunk)
			nextOffset, err := appendChunkWithRetry(ctx, client, upload.ID, token, offset, chunk)
			if err != nil {
				return fmt.Errorf("upload chunk for %q at offset %d: %w", name, offset, err)
			}
			if nextOffset > offset {
				offset = nextOffset
			} else {
				offset += int64(n)
			}
			progress.Update(offset)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return fmt.Errorf("read %q: %w", name, readErr)
		}
	}
	progress.Done(offset)

	sumHex := hex.EncodeToString(hasher.Sum(nil))
	if err := client.CompleteUpload(ctx, upload.ID, token, sumHex); err != nil {
		return fmt.Errorf("complete upload for %q: %w", name, err)
	}
	fmt.Fprintf(stderr, "uploaded %s (%s)\n", name, formatBytes(plainSize))
	return nil
}

func buildCLIShareURL(baseURL, shareID, code, shareKey string) string {
	base := strings.TrimRight(baseURL, "/") + "/s/" + url.PathEscape(shareID)
	var parts []string
	if code != "" {
		parts = append(parts, "code="+code)
	}
	if shareKey != "" {
		parts = append(parts, "k="+shareKey)
	}
	if len(parts) == 0 {
		return base
	}
	return base + "#" + strings.Join(parts, "&")
}

func formatCode(code string) string {
	if len(code) == 7 {
		return code[:3] + "-" + code[3:]
	}
	if len(code) == 6 {
		return code[:3] + "-" + code[3:]
	}
	return code
}
