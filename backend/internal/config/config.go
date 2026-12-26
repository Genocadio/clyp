// Package config loads Clyp backend configuration from environment variables.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Mode identifies the deployment environment.
type Mode string

const (
	ModeCloud Mode = "cloud"
	ModeLocal Mode = "local"
)

// Starting defaults from the architecture baseline. They are configurable and
// are not proven capacity limits.
const (
	DefaultMaxFileSize                 int64 = 250 << 20
	DefaultMaxFilesPerShare                  = 20
	DefaultMaxShareSize                int64 = 500 << 20
	DefaultShareLifetime                     = 2 * time.Hour
	DefaultMaxShareLifetime                  = 24 * time.Hour
	DefaultUploadWindow                      = time.Hour
	DefaultCodeLength                        = 7
	DefaultCodeDiscoveryLifetime             = 10 * time.Minute
	DefaultPendingAccessLifetime             = 5 * time.Minute
	DefaultMaxConcurrentUploads              = 3
	DefaultMaxConcurrentDownloads            = 5
	DefaultMaxSessionsPerIP                  = 10
	DefaultRecipientCapabilityLifetime       = 30 * time.Minute
	DefaultDownloadLeaseLifetime             = 5 * time.Minute
	DefaultTURNCredentialLifetime            = 10 * time.Minute
	DefaultTransferSessionLifetime           = 30 * time.Minute
	DefaultTransferTicketLifetime            = 30 * time.Second
	DefaultFallbackStartLifetime             = 2 * time.Minute

	DefaultResolvePerMinute         = 30
	DefaultRequestsPerMinute        = 10
	DefaultClaimsPerMinute          = 20
	DefaultShareCreatesPerMinute    = 15
	DefaultTransferCreatesPerMinute = 10
	DefaultTransferJoinsPerMinute   = 5
	DefaultRoomCreatesPerMinute     = 5
	DefaultRoomJoinsPerMinute       = 5
	DefaultPerCodeAttempts          = 60
	DefaultPINFailures              = 5
	DefaultPINBaseDelay             = time.Second
	DefaultPINMaxDelay              = time.Minute

	// DefaultWorkerHTTPAddr is loopback-only so the worker's health and metrics
	// endpoints are not exposed publicly by default.
	DefaultWorkerHTTPAddr = "127.0.0.1:8081"

	// HTTP server deadlines. A slow client must not hold a connection open for
	// free. Read and write are generous because one upload chunk or one download
	// can be large; idle covers keep-alive connections between requests.
	DefaultHTTPReadTimeout    = 5 * time.Minute
	DefaultHTTPWriteTimeout   = 5 * time.Minute
	DefaultHTTPIdleTimeout    = 2 * time.Minute
	DefaultHTTPMaxHeaderBytes = 64 << 10
)

// Config is the complete backend configuration.
type Config struct {
	Mode            Mode
	HTTP            HTTP
	Store           Store
	Storage         ObjectStorage
	Limits          Limits
	Security        Security
	TURN            TURN
	RateLimits      RateLimits
	CleanupInterval time.Duration
	Worker          Worker
	LAN             LAN
}

// LAN configures how a local-mode server makes itself reachable from other
// devices on the same network. Cloud deployments sit behind a reverse proxy and
// never advertise themselves.
type LAN struct {
	// Announce prints the server's LAN URLs and a QR code at startup.
	Announce bool
	// MDNS answers multicast DNS queries for MDNSName + ".local" and advertises
	// an _http._tcp / _https._tcp service, so devices can open http(s)://clyp.local.
	MDNS     bool
	MDNSName string
}

// RateLimits configures short-lived abuse throttling for the public access
// endpoints. Limits are per process: they reset on restart and are not shared
// between instances.
type RateLimits struct {
	// TrustProxy honors X-Forwarded-For and X-Real-IP. Enable it only when every
	// request arrives through a reverse proxy you control.
	TrustProxy bool
	// ResolvePerMinute bounds code resolution attempts per client address.
	ResolvePerMinute int
	// RequestsPerMinute bounds approval request creation per client address.
	RequestsPerMinute int
	// ClaimsPerMinute bounds claim attempts per client address.
	ClaimsPerMinute int
	// ShareCreatesPerMinute bounds share creation per client address.
	ShareCreatesPerMinute    int
	TransferCreatesPerMinute int
	TransferJoinsPerMinute   int
	// RoomCreatesPerMinute bounds direct-room creation per client address.
	RoomCreatesPerMinute int
	// RoomJoinsPerMinute bounds room join requests per client address.
	RoomJoinsPerMinute int
	// PerCode bounds attempts against one code from one client over its
	// discovery lifetime, so a single client cannot exhaust a code for others.
	PerCode int
	// PINFailures is the number of wrong PINs tolerated before delays begin.
	PINFailures int
	// PINBaseDelay is the first PIN penalty; it doubles per further failure.
	PINBaseDelay time.Duration
	// PINMaxDelay caps the PIN penalty.
	PINMaxDelay time.Duration
}

// Security holds server-side secrets used for keyed lookups. Values are never
// logged and never leave the process.
type Security struct {
	// CodeKeyVersion is the HMAC key version used for new numeric codes.
	CodeKeyVersion int
	// CodeKeys maps key version to HMAC key, allowing rotation overlap.
	CodeKeys map[int][]byte
}

// TURN contains optional ICE server settings. The shared secret is server-only
// and is used to mint short-lived TURN REST credentials.
type TURN struct {
	STUNURLs           []string
	TURNURLs           []string
	SharedSecret       string
	CredentialLifetime time.Duration
}

// HTTP contains the HTTP server settings.
type HTTP struct {
	Addr            string
	ShutdownTimeout time.Duration
	// ReadTimeout bounds reading the request, including the body, so a client
	// cannot send one byte at a time forever.
	ReadTimeout time.Duration
	// WriteTimeout bounds writing the response, including streamed downloads.
	WriteTimeout time.Duration
	// IdleTimeout bounds how long a kept-alive connection may wait for the next
	// request.
	IdleTimeout time.Duration
	// MaxHeaderBytes caps the request header size.
	MaxHeaderBytes int
	// TLSCertFile and TLSKeyFile serve HTTPS directly (e.g. an mkcert
	// certificate). Browsers need HTTPS on a LAN address for the camera,
	// clipboard, OPFS and crypto.subtle.
	TLSCertFile string
	TLSKeyFile  string
	// TLSSelfSigned (local mode only) serves HTTPS with a self-signed
	// certificate kept in the data directory. Browsers show a warning once.
	TLSSelfSigned bool
}

// Store contains persistence and local storage settings.
type Store struct {
	DataDir     string
	DatabaseURL string
}

// ObjectStorage configures the selected storage backend.
type ObjectStorage struct {
	Driver         string
	S3Endpoint     string
	S3Bucket       string
	S3AccessKey    string
	S3SecretKey    string
	S3SessionToken string
	S3Region       string
	// S3PresignDownloads lets downloads redirect to a signed bucket URL. Turn
	// it off when the bucket endpoint is not reachable from a browser.
	S3PresignDownloads bool
}

// Worker contains background worker settings.
type Worker struct {
	// HTTPAddr is where the worker serves /healthz, /readyz, and /metrics so a
	// silently failing sweep loop is observable. Set it to "off" to disable the
	// endpoints and run the worker without a listener.
	HTTPAddr string
}

// Limits contains quotas and lifetimes enforced by the backend.
type Limits struct {
	MaxFileSize            int64
	MaxFilesPerShare       int
	MaxShareSize           int64
	DefaultShareLifetime   time.Duration
	MaxShareLifetime       time.Duration
	UploadWindow           time.Duration
	CodeLength             int
	CodeDiscoveryLifetime  time.Duration
	PendingAccessLifetime  time.Duration
	MaxConcurrentUploads   int
	MaxConcurrentDownloads int
	MaxSessionsPerIP       int
	// RecipientCapabilityLifetime bounds a capability issued by an access claim.
	RecipientCapabilityLifetime time.Duration
	// DownloadLeaseLifetime bounds one logical download.
	DownloadLeaseLifetime   time.Duration
	TransferSessionLifetime time.Duration
	TransferTicketLifetime  time.Duration
	FallbackStartLifetime   time.Duration
}

// Load reads configuration from CLYP_* environment variables. It returns an
// error listing every invalid or missing value rather than failing on the
// first one.
func Load() (Config, error) {
	l := &loader{}

	mode := Mode(envString("CLYP_MODE", string(ModeLocal)))
	if mode != ModeCloud && mode != ModeLocal {
		l.errs = append(l.errs, fmt.Errorf("CLYP_MODE must be %q or %q, got %q", ModeCloud, ModeLocal, mode))
	}

	dataDir := envString("CLYP_DATA_DIR", "data")
	databaseURL := envString("CLYP_DATABASE_URL", "")
	if databaseURL == "" {
		if mode == ModeCloud {
			l.errs = append(l.errs, errors.New("CLYP_DATABASE_URL is required in cloud mode"))
		} else {
			databaseURL = dataDir + "/clyp.db"
		}
	}

	cfg := Config{
		Mode: mode,
		HTTP: HTTP{
			Addr:            envString("CLYP_HTTP_ADDR", ":8080"),
			ShutdownTimeout: l.duration("CLYP_HTTP_SHUTDOWN_TIMEOUT", 10*time.Second),
			ReadTimeout:     l.duration("CLYP_HTTP_READ_TIMEOUT", DefaultHTTPReadTimeout),
			WriteTimeout:    l.duration("CLYP_HTTP_WRITE_TIMEOUT", DefaultHTTPWriteTimeout),
			IdleTimeout:     l.duration("CLYP_HTTP_IDLE_TIMEOUT", DefaultHTTPIdleTimeout),
			MaxHeaderBytes:  int(l.byteSize("CLYP_HTTP_MAX_HEADER_BYTES", DefaultHTTPMaxHeaderBytes)),
			TLSCertFile:     strings.TrimSpace(envString("CLYP_TLS_CERT_FILE", "")),
			TLSKeyFile:      strings.TrimSpace(envString("CLYP_TLS_KEY_FILE", "")),
			TLSSelfSigned:   l.boolValue("CLYP_TLS_SELF_SIGNED", false),
		},
		Store: Store{
			DataDir:     dataDir,
			DatabaseURL: databaseURL,
		},
		Storage: l.objectStorage(mode),
		Limits: Limits{
			MaxFileSize:            l.byteSize("CLYP_MAX_FILE_SIZE", DefaultMaxFileSize),
			MaxFilesPerShare:       l.intValue("CLYP_MAX_FILES_PER_SHARE", DefaultMaxFilesPerShare),
			MaxShareSize:           l.byteSize("CLYP_MAX_SHARE_SIZE", DefaultMaxShareSize),
			DefaultShareLifetime:   l.duration("CLYP_DEFAULT_SHARE_LIFETIME", DefaultShareLifetime),
			MaxShareLifetime:       l.duration("CLYP_MAX_SHARE_LIFETIME", DefaultMaxShareLifetime),
			UploadWindow:           l.duration("CLYP_UPLOAD_WINDOW", DefaultUploadWindow),
			CodeLength:             l.codeLength(),
			CodeDiscoveryLifetime:  l.duration("CLYP_CODE_DISCOVERY_LIFETIME", DefaultCodeDiscoveryLifetime),
			PendingAccessLifetime:  l.duration("CLYP_PENDING_ACCESS_LIFETIME", DefaultPendingAccessLifetime),
			MaxConcurrentUploads:   l.intValue("CLYP_MAX_CONCURRENT_UPLOADS", DefaultMaxConcurrentUploads),
			MaxConcurrentDownloads: l.intValue("CLYP_MAX_CONCURRENT_DOWNLOADS", DefaultMaxConcurrentDownloads),
			MaxSessionsPerIP:       l.intValue("CLYP_MAX_SESSIONS_PER_IP", DefaultMaxSessionsPerIP),

			RecipientCapabilityLifetime: l.duration("CLYP_RECIPIENT_CAPABILITY_LIFETIME", DefaultRecipientCapabilityLifetime),
			DownloadLeaseLifetime:       l.duration("CLYP_DOWNLOAD_LEASE_LIFETIME", DefaultDownloadLeaseLifetime),
			TransferSessionLifetime:     l.duration("CLYP_TRANSFER_SESSION_LIFETIME", DefaultTransferSessionLifetime),
			TransferTicketLifetime:      l.duration("CLYP_TRANSFER_TICKET_LIFETIME", DefaultTransferTicketLifetime),
			FallbackStartLifetime:       l.duration("CLYP_FALLBACK_START_LIFETIME", DefaultFallbackStartLifetime),
		},
		Security:        l.security(mode),
		TURN:            l.turn(),
		RateLimits:      l.rateLimits(),
		CleanupInterval: l.duration("CLYP_CLEANUP_INTERVAL", time.Minute),
		Worker: Worker{
			HTTPAddr: l.workerHTTPAddr(),
		},
		LAN: l.lan(mode),
	}
	l.validateTLS(mode, cfg.HTTP)

	if err := errors.Join(l.errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

var mdnsNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (l *loader) lan(mode Mode) LAN {
	local := mode == ModeLocal
	lan := LAN{
		Announce: l.boolValue("CLYP_LAN_ANNOUNCE", local),
		MDNS:     l.boolValue("CLYP_MDNS", local),
		MDNSName: strings.ToLower(strings.TrimSpace(envString("CLYP_MDNS_NAME", "clyp"))),
	}
	if !local && (lan.Announce || lan.MDNS) {
		l.errs = append(l.errs, errors.New("CLYP_LAN_ANNOUNCE and CLYP_MDNS are only available in local mode"))
	}
	if !mdnsNamePattern.MatchString(lan.MDNSName) {
		l.errs = append(l.errs, fmt.Errorf("CLYP_MDNS_NAME=%q: must be one DNS label (a-z, 0-9, hyphen)", lan.MDNSName))
	}
	return lan
}

func (l *loader) validateTLS(mode Mode, http HTTP) {
	if (http.TLSCertFile == "") != (http.TLSKeyFile == "") {
		l.errs = append(l.errs, errors.New("CLYP_TLS_CERT_FILE and CLYP_TLS_KEY_FILE must be set together"))
	}
	if http.TLSSelfSigned && http.TLSCertFile != "" {
		l.errs = append(l.errs, errors.New("CLYP_TLS_SELF_SIGNED cannot be combined with CLYP_TLS_CERT_FILE"))
	}
	if http.TLSSelfSigned && mode != ModeLocal {
		l.errs = append(l.errs, errors.New("CLYP_TLS_SELF_SIGNED is only available in local mode"))
	}
}

func (l *loader) turn() TURN {
	stunURLs := l.iceURLs("CLYP_STUN_URLS", "stun", "stuns")
	turnURLs := l.iceURLs("CLYP_TURN_URLS", "turn", "turns")
	secret := strings.TrimSpace(envString("CLYP_TURN_SHARED_SECRET", ""))
	if len(turnURLs) > 0 && len(secret) < 32 {
		l.errs = append(l.errs, errors.New("CLYP_TURN_SHARED_SECRET must contain at least 32 characters when CLYP_TURN_URLS is set"))
	}
	if len(turnURLs) == 0 && secret != "" {
		l.errs = append(l.errs, errors.New("CLYP_TURN_URLS is required when CLYP_TURN_SHARED_SECRET is set"))
	}
	return TURN{
		STUNURLs:           stunURLs,
		TURNURLs:           turnURLs,
		SharedSecret:       secret,
		CredentialLifetime: l.duration("CLYP_TURN_CREDENTIAL_LIFETIME", DefaultTURNCredentialLifetime),
	}
}

func (l *loader) iceURLs(key string, allowedSchemes ...string) []string {
	raw := strings.TrimSpace(envString(key, ""))
	if raw == "" {
		return nil
	}
	urls := strings.Split(raw, ",")
	for i := range urls {
		value := strings.TrimSpace(urls[i])
		parsed, err := url.Parse(value)
		validScheme := false
		for _, scheme := range allowedSchemes {
			if parsed != nil && parsed.Scheme == scheme {
				validScheme = true
				break
			}
		}
		if err != nil || value == "" || strings.ContainsAny(value, "\r\n\t ") ||
			!validScheme || (parsed.Host == "" && parsed.Opaque == "") {
			l.errs = append(l.errs, fmt.Errorf("%s contains an invalid ICE URL", key))
			continue
		}
		urls[i] = value
	}
	return urls
}

type loader struct {
	errs []error
}

func envString(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// workerHTTPAddr loads the worker's observability listen address. "off"
// disables the listener; an address without a port is rejected.
func (l *loader) workerHTTPAddr() string {
	raw := strings.TrimSpace(envString("CLYP_WORKER_HTTP_ADDR", DefaultWorkerHTTPAddr))
	if strings.EqualFold(raw, "off") {
		return ""
	}
	if !strings.Contains(raw, ":") {
		l.errs = append(l.errs, fmt.Errorf("CLYP_WORKER_HTTP_ADDR=%q: must be host:port or \"off\"", raw))
		return DefaultWorkerHTTPAddr
	}
	return raw
}

func (l *loader) objectStorage(mode Mode) ObjectStorage {
	defaultDriver := "filesystem"
	if mode == ModeCloud {
		defaultDriver = "s3"
	}

	cfg := ObjectStorage{
		Driver:         strings.ToLower(strings.TrimSpace(envString("CLYP_STORAGE_DRIVER", defaultDriver))),
		S3Endpoint:     strings.TrimSpace(envString("CLYP_S3_ENDPOINT", "")),
		S3Bucket:       strings.TrimSpace(envString("CLYP_S3_BUCKET", "")),
		S3AccessKey:    strings.TrimSpace(envString("CLYP_S3_ACCESS_KEY", "")),
		S3SecretKey:    strings.TrimSpace(envString("CLYP_S3_SECRET_KEY", "")),
		S3SessionToken: strings.TrimSpace(envString("CLYP_S3_SESSION_TOKEN", "")),
		S3Region:       strings.TrimSpace(envString("CLYP_S3_REGION", "us-east-1")),

		S3PresignDownloads: l.boolValue("CLYP_S3_PRESIGN_DOWNLOADS", true),
	}

	switch cfg.Driver {
	case "filesystem":
	case "s3":
		for _, required := range []struct {
			name  string
			value string
		}{
			{"CLYP_S3_ENDPOINT", cfg.S3Endpoint},
			{"CLYP_S3_BUCKET", cfg.S3Bucket},
			{"CLYP_S3_ACCESS_KEY", cfg.S3AccessKey},
			{"CLYP_S3_SECRET_KEY", cfg.S3SecretKey},
		} {
			if required.value == "" {
				l.errs = append(l.errs, fmt.Errorf("%s is required when CLYP_STORAGE_DRIVER=s3", required.name))
			}
		}
		if cfg.S3Region == "" {
			l.errs = append(l.errs, errors.New("CLYP_S3_REGION must not be empty"))
		}
	default:
		l.errs = append(l.errs, fmt.Errorf("CLYP_STORAGE_DRIVER must be %q or %q, got %q", "filesystem", "s3", cfg.Driver))
	}
	return cfg
}

// rateLimits loads the public-endpoint throttling settings.
func (l *loader) rateLimits() RateLimits {
	return RateLimits{
		TrustProxy:               l.boolValue("CLYP_RATE_LIMIT_TRUST_PROXY", false),
		ResolvePerMinute:         l.intValue("CLYP_RATE_LIMIT_RESOLVE_PER_MINUTE", DefaultResolvePerMinute),
		RequestsPerMinute:        l.intValue("CLYP_RATE_LIMIT_REQUESTS_PER_MINUTE", DefaultRequestsPerMinute),
		ClaimsPerMinute:          l.intValue("CLYP_RATE_LIMIT_CLAIMS_PER_MINUTE", DefaultClaimsPerMinute),
		ShareCreatesPerMinute:    l.intValue("CLYP_RATE_LIMIT_SHARE_CREATES_PER_MINUTE", DefaultShareCreatesPerMinute),
		TransferCreatesPerMinute: l.intValue("CLYP_RATE_LIMIT_TRANSFER_CREATES_PER_MINUTE", DefaultTransferCreatesPerMinute),
		TransferJoinsPerMinute:   l.intValue("CLYP_RATE_LIMIT_TRANSFER_JOINS_PER_MINUTE", DefaultTransferJoinsPerMinute),
		RoomCreatesPerMinute:     l.intValue("CLYP_RATE_LIMIT_ROOM_CREATES_PER_MINUTE", DefaultRoomCreatesPerMinute),
		RoomJoinsPerMinute:       l.intValue("CLYP_RATE_LIMIT_ROOM_JOINS_PER_MINUTE", DefaultRoomJoinsPerMinute),
		PerCode:                  l.intValue("CLYP_RATE_LIMIT_PER_CODE", DefaultPerCodeAttempts),
		PINFailures:              l.intValue("CLYP_RATE_LIMIT_PIN_FAILURES", DefaultPINFailures),
		PINBaseDelay:             l.duration("CLYP_RATE_LIMIT_PIN_BASE_DELAY", DefaultPINBaseDelay),
		PINMaxDelay:              l.duration("CLYP_RATE_LIMIT_PIN_MAX_DELAY", DefaultPINMaxDelay),
	}
}

// security loads the numeric-code HMAC key ring. Cloud deployments must supply
// a key explicitly; local deployments generate an ephemeral one so a
// zero-configuration server still has keyed code lookups. An ephemeral key
// invalidates outstanding codes on restart, which is acceptable for a
// short-lived discovery code.
func (l *loader) security(mode Mode) Security {
	version := l.intValue("CLYP_CODE_KEY_VERSION", 1)

	current := strings.TrimSpace(envString("CLYP_CODE_HMAC_KEY", ""))
	previous := strings.TrimSpace(envString("CLYP_CODE_HMAC_KEY_PREVIOUS", ""))

	if current == "" {
		if mode == ModeCloud {
			l.errs = append(l.errs, errors.New("CLYP_CODE_HMAC_KEY is required in cloud mode"))
			return Security{CodeKeyVersion: version, CodeKeys: map[int][]byte{}}
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			l.errs = append(l.errs, fmt.Errorf("CLYP_CODE_HMAC_KEY: generate development key: %w", err))
			return Security{CodeKeyVersion: version, CodeKeys: map[int][]byte{}}
		}
		return Security{CodeKeyVersion: version, CodeKeys: map[int][]byte{version: key}}
	}

	keys := make(map[int][]byte, 2)
	decoded, err := decodeKey(current)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("CLYP_CODE_HMAC_KEY: %w", err))
	} else {
		keys[version] = decoded
	}

	if previous != "" {
		if version <= 1 {
			l.errs = append(l.errs, errors.New("CLYP_CODE_KEY_VERSION must be greater than 1 when CLYP_CODE_HMAC_KEY_PREVIOUS is set"))
		} else if decodedPrev, err := decodeKey(previous); err != nil {
			l.errs = append(l.errs, fmt.Errorf("CLYP_CODE_HMAC_KEY_PREVIOUS: %w", err))
		} else {
			keys[version-1] = decodedPrev
		}
	}

	return Security{CodeKeyVersion: version, CodeKeys: keys}
}

// decodeKey accepts a base64 or hex encoded HMAC key of at least 16 bytes.
func decodeKey(raw string) ([]byte, error) {
	var key []byte
	var err error
	switch {
	case len(raw) == 64 && isHex(raw):
		key, err = hex.DecodeString(raw)
	default:
		key, err = base64.StdEncoding.DecodeString(raw)
		if err != nil {
			key, err = base64.RawURLEncoding.DecodeString(raw)
		}
	}
	if err != nil {
		return nil, errors.New("must be base64 or hex encoded")
	}
	if len(key) < 16 {
		return nil, errors.New("must decode to at least 16 bytes")
	}
	return key, nil
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func (l *loader) duration(key string, fallback time.Duration) time.Duration {
	raw := envString(key, "")
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		l.errs = append(l.errs, fmt.Errorf("%s=%q: must be a positive duration such as 2h or 30m", key, raw))
		return fallback
	}
	return value
}

func (l *loader) boolValue(key string, fallback bool) bool {
	raw := strings.ToLower(strings.TrimSpace(envString(key, "")))
	switch raw {
	case "":
		return fallback
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		l.errs = append(l.errs, fmt.Errorf("%s=%q: must be true or false", key, raw))
		return fallback
	}
}

func (l *loader) intValue(key string, fallback int) int {
	raw := envString(key, "")
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		l.errs = append(l.errs, fmt.Errorf("%s=%q: must be a positive integer", key, raw))
		return fallback
	}
	return value
}

func (l *loader) codeLength() int {
	length := l.intValue("CLYP_CODE_LENGTH", DefaultCodeLength)
	// 6 is the old setting (six random digits); it now means six digits plus a
	// check digit, so existing deployments keep starting.
	if length != DefaultCodeLength && length != DefaultCodeLength-1 {
		l.errs = append(l.errs, fmt.Errorf("CLYP_CODE_LENGTH must be %d; room and share codes use six digits plus a check digit", DefaultCodeLength))
	}
	return DefaultCodeLength
}

func (l *loader) byteSize(key string, fallback int64) int64 {
	raw := envString(key, "")
	if raw == "" {
		return fallback
	}
	value, err := parseByteSize(raw)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s=%q: %w", key, raw, err))
		return fallback
	}
	if value <= 0 {
		l.errs = append(l.errs, fmt.Errorf("%s=%q: must be greater than zero", key, raw))
		return fallback
	}
	return value
}

// parseByteSize accepts a plain byte count or a human-readable size such as
// "250MB" or "1.5GB".
func parseByteSize(raw string) (int64, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return 0, errors.New("empty size")
	}

	factor := int64(1)
	for _, unit := range []struct {
		suffix string
		factor int64
	}{
		{"TB", 1 << 40},
		{"GB", 1 << 30},
		{"MB", 1 << 20},
		{"KB", 1 << 10},
		{"B", 1},
	} {
		if strings.HasSuffix(s, unit.suffix) {
			factor = unit.factor
			s = strings.TrimSpace(strings.TrimSuffix(s, unit.suffix))
			break
		}
	}

	value, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size: %w", err)
	}
	if value < 0 {
		return 0, errors.New("size must not be negative")
	}

	bytes := value * float64(factor)
	if bytes > float64(1<<62) {
		return 0, errors.New("size is too large")
	}
	return int64(bytes), nil
}
