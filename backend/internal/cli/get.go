package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"clyp.app/backend/internal/sharee2ee"
)

var (
	sharePathPattern = regexp.MustCompile(`^(.*)/s/(shr_[a-z0-9]{12,32})(?:/.*)?$`)
	digitsOnly       = regexp.MustCompile(`^\d{6,7}$`)
)

// ParsedTarget holds the server, code, and optional E2EE key parsed from a CLI argument.
type ParsedTarget struct {
	Server  string
	ShareID string
	Code    string
	Key     string
}

// ParseTarget parses either a full Clyp share URL (including subpath mounts and
// `#code=...&k=...` fragments) or a bare 6/7-digit access code.
func ParseTarget(raw, defaultServer string) (ParsedTarget, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ParsedTarget{}, fmt.Errorf("%w: missing share link or access code", errUsage)
	}
	cleanedDigits := strings.ReplaceAll(strings.ReplaceAll(trimmed, "-", ""), " ", "")
	if digitsOnly.MatchString(cleanedDigits) {
		return ParsedTarget{
			Server: strings.TrimRight(defaultServer, "/"),
			Code:   cleanedDigits,
		}, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ParsedTarget{}, fmt.Errorf("%w: expected a Clyp share URL or 6/7-digit access code", errUsage)
	}

	target := ParsedTarget{
		Server: parsed.Scheme + "://" + parsed.Host,
	}
	if m := sharePathPattern.FindStringSubmatch(parsed.Path); m != nil {
		if m[1] != "" {
			target.Server += strings.TrimRight(m[1], "/")
		}
		target.ShareID = m[2]
	} else if parsed.Path != "" && parsed.Path != "/" {
		target.Server += strings.TrimRight(parsed.Path, "/")
	}

	if parsed.Fragment != "" {
		for _, part := range strings.Split(parsed.Fragment, "&") {
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			switch k {
			case "code", "room":
				digits := strings.ReplaceAll(strings.TrimSpace(v), "-", "")
				if digitsOnly.MatchString(digits) {
					target.Code = digits
				}
			case "k":
				if sharee2ee.IsValidKey(strings.TrimSpace(v)) {
					target.Key = strings.TrimSpace(v)
				}
			}
		}
	}
	return target, nil
}

// RunGet implements `clyp get [flags] <url-or-code>`.
func RunGet(ctx context.Context, args []string, stdout, stderr io.Writer, httpClient *http.Client) error {
	fs := flag.NewFlagSet("clyp get", flag.ContinueOnError)
	fs.SetOutput(stderr)

	server := fs.String("server", DefaultServer(os.Getenv), "Clyp server base URL (used with bare access codes)")
	codeFlag := fs.String("code", "", "access code (overrides or supplements a URL without #code=)")
	keyFlag := fs.String("key", "", "end-to-end decryption key (overrides #k=)")
	pin := fs.String("pin", "", "share PIN if required")
	insecure := fs.Bool("insecure", false, "skip TLS certificate verification (for self-signed LAN HTTPS)")
	outDir := fs.String("out", ".", "directory to write downloaded files")
	toStdout := fs.Bool("stdout", false, "write single file or note directly to stdout")
	overwrite := fs.Bool("overwrite", false, "overwrite existing files instead of appending a counter")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: clyp get [flags] <share-url-or-code>")
		fmt.Fprintln(stderr, "\nDownloads and decrypts items from a Clyp share.")
		fmt.Fprintln(stderr, "\nFlags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	if fs.NArg() != 1 {
		fs.Usage()
		return fmt.Errorf("%w: expected exactly one share URL or access code", errUsage)
	}

	target, err := ParseTarget(fs.Arg(0), *server)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*codeFlag) != "" {
		target.Code = strings.ReplaceAll(strings.TrimSpace(*codeFlag), "-", "")
	}
	if strings.TrimSpace(*keyFlag) != "" {
		target.Key = strings.TrimSpace(*keyFlag)
	}
	if target.Code == "" {
		return fmt.Errorf("%w: share URL has no #code= fragment; pass --code <digits>", errUsage)
	}

	if httpClient == nil {
		httpClient = NewHTTPClient(*insecure)
	}
	client := NewClient(target.Server, httpClient)
	resolved, err := client.ResolveCode(ctx, target.Code)
	if err != nil {
		return fmt.Errorf("resolve code: %w", err)
	}
	if target.ShareID != "" && resolved.ShareID != target.ShareID {
		return fmt.Errorf("access code does not belong to share %s", target.ShareID)
	}
	if resolved.RequiresApproval {
		return errors.New("this share requires interactive sender approval; open it in a browser")
	}
	if resolved.RequiresPIN && strings.TrimSpace(*pin) == "" {
		return errors.New("this share requires a PIN; pass --pin <pin>")
	}

	claimed, err := client.ClaimAccess(ctx, target.Code, strings.TrimSpace(*pin))
	if err != nil {
		return fmt.Errorf("claim access: %w", err)
	}

	items, err := client.ListRecipientItems(ctx, claimed.CapabilityToken)
	if err != nil {
		return fmt.Errorf("list share items: %w", err)
	}
	if len(items) == 0 {
		fmt.Fprintln(stderr, "share has no items")
		return nil
	}
	if *toStdout && len(items) > 1 {
		return errors.New("--stdout can only be used when the share contains a single item")
	}
	if !*toStdout {
		if err := os.MkdirAll(*outDir, 0o755); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
	}

	for _, item := range items {
		if err := downloadSingleItem(ctx, client, item, claimed.CapabilityToken, target.Key, *outDir, *toStdout, *overwrite, stdout, stderr); err != nil {
			return err
		}
	}
	return nil
}

func downloadSingleItem(
	ctx context.Context,
	client *Client,
	item ShareItem,
	token, shareKey, outDir string,
	toStdout, overwrite bool,
	stdout, stderr io.Writer,
) error {
	claim, err := client.ClaimDownload(ctx, item.ID, token)
	if err != nil {
		return fmt.Errorf("claim download for %q: %w", item.Name, err)
	}
	release := func() {
		_ = client.ReleaseLease(context.Background(), claim.Lease.ID, token)
	}

	resp, err := client.OpenDownload(ctx, claim.DownloadURL, token)
	if err != nil {
		release()
		return fmt.Errorf("download %q: %w", item.Name, err)
	}
	defer resp.Body.Close()

	if item.Kind == "text" {
		rawBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			release()
			return fmt.Errorf("read text item: %w", err)
		}
		name := item.Name
		text := string(rawBytes)
		if sharee2ee.IsEncryptedText(text) {
			opened, err := sharee2ee.OpenText(text, shareKey)
			if err != nil {
				release()
				return fmt.Errorf("decrypt text item: %w", err)
			}
			name = opened.Name
			text = opened.Text
		}
		if toStdout {
			if _, err := io.WriteString(stdout, text); err != nil {
				release()
				return err
			}
		} else {
			dest, err := uniqueDestPath(outDir, safeFilename(name), overwrite)
			if err != nil {
				release()
				return err
			}
			if err := os.WriteFile(dest, []byte(text), 0o600); err != nil {
				release()
				return err
			}
			fmt.Fprintf(stderr, "saved note -> %s\n", dest)
		}
		return client.CompleteLease(ctx, claim.Lease.ID, token, item.Size)
	}

	progress := newProgressReporter(stderr, "downloading "+item.Name, item.Size)
	counted := &progressReader{r: resp.Body, prog: progress}
	buffered := bufio.NewReaderSize(counted, 64*1024)
	head, _ := buffered.Peek(len(sharee2ee.MagicText))
	encrypted := sharee2ee.IsEncryptedBytes(head)

	if toStdout {
		if encrypted {
			if _, err := sharee2ee.DecryptStream(buffered, stdout, shareKey, item.Size); err != nil {
				release()
				return fmt.Errorf("decrypt %q: %w", item.Name, err)
			}
		} else {
			if _, err := io.Copy(stdout, buffered); err != nil {
				release()
				return fmt.Errorf("stream %q: %w", item.Name, err)
			}
		}
		progress.Done(item.Size)
		return client.CompleteLease(ctx, claim.Lease.ID, token, item.Size)
	}

	tmp, err := os.CreateTemp(outDir, ".clyp-download-*")
	if err != nil {
		release()
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	finalName := item.Name
	var written int64
	if encrypted {
		meta, err := sharee2ee.DecryptStream(buffered, tmp, shareKey, item.Size)
		if err != nil {
			cleanupTmp()
			release()
			return fmt.Errorf("decrypt %q: %w", item.Name, err)
		}
		finalName = meta.Name
		written = meta.Size
	} else {
		n, err := io.Copy(tmp, buffered)
		if err != nil {
			cleanupTmp()
			release()
			return fmt.Errorf("write %q: %w", item.Name, err)
		}
		written = n
	}
	progress.Done(item.Size)

	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		release()
		return err
	}

	dest, err := uniqueDestPath(outDir, safeFilename(finalName), overwrite)
	if err != nil {
		_ = os.Remove(tmpPath)
		release()
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		release()
		return err
	}

	if err := client.CompleteLease(ctx, claim.Lease.ID, token, item.Size); err != nil {
		return fmt.Errorf("record completed download for %q: %w", dest, err)
	}
	fmt.Fprintf(stderr, "saved %s (%d bytes)\n", dest, written)
	return nil
}

// safeFilename strips directory traversal, slashes, and control characters so a
// malicious sender cannot write outside the target output directory.
func safeFilename(raw string) string {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	base := filepath.Base(normalized)
	var b strings.Builder
	for _, r := range base {
		if r == 0 || r == '/' || r == '\\' || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "file"
	}
	return cleaned
}

func uniqueDestPath(dir, name string, overwrite bool) (string, error) {
	candidate := filepath.Join(dir, name)
	if overwrite {
		return candidate, nil
	}
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); errors.Is(err, os.ErrNotExist) {
			return next, nil
		}
	}
	return "", fmt.Errorf("could not find unused filename for %q in %q", name, dir)
}
