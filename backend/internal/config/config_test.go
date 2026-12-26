package config

import (
	"strings"
	"testing"
	"time"
)

var envKeys = []string{
	"CLYP_MODE",
	"CLYP_HTTP_ADDR",
	"CLYP_HTTP_SHUTDOWN_TIMEOUT",
	"CLYP_HTTP_READ_TIMEOUT",
	"CLYP_HTTP_WRITE_TIMEOUT",
	"CLYP_HTTP_IDLE_TIMEOUT",
	"CLYP_HTTP_MAX_HEADER_BYTES",
	"CLYP_WORKER_HTTP_ADDR",
	"CLYP_DATA_DIR",
	"CLYP_DATABASE_URL",
	"CLYP_STORAGE_DRIVER",
	"CLYP_S3_ENDPOINT",
	"CLYP_S3_BUCKET",
	"CLYP_S3_ACCESS_KEY",
	"CLYP_S3_SECRET_KEY",
	"CLYP_S3_SESSION_TOKEN",
	"CLYP_S3_REGION",
	"CLYP_MAX_FILE_SIZE",
	"CLYP_MAX_FILES_PER_SHARE",
	"CLYP_MAX_SHARE_SIZE",
	"CLYP_DEFAULT_SHARE_LIFETIME",
	"CLYP_MAX_SHARE_LIFETIME",
	"CLYP_CODE_LENGTH",
	"CLYP_CODE_DISCOVERY_LIFETIME",
	"CLYP_PENDING_ACCESS_LIFETIME",
	"CLYP_MAX_CONCURRENT_UPLOADS",
	"CLYP_MAX_CONCURRENT_DOWNLOADS",
	"CLYP_MAX_SESSIONS_PER_IP",
	"CLYP_CLEANUP_INTERVAL",
	"CLYP_STUN_URLS",
	"CLYP_TURN_URLS",
	"CLYP_TURN_SHARED_SECRET",
	"CLYP_TURN_CREDENTIAL_LIFETIME",
	"CLYP_TLS_CERT_FILE",
	"CLYP_TLS_KEY_FILE",
	"CLYP_TLS_SELF_SIGNED",
	"CLYP_LAN_ANNOUNCE",
	"CLYP_MDNS",
	"CLYP_MDNS_NAME",
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range envKeys {
		t.Setenv(key, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Mode != ModeLocal {
		t.Errorf("Mode = %q, want %q", cfg.Mode, ModeLocal)
	}
	if cfg.HTTP.Addr != ":8080" {
		t.Errorf("HTTP.Addr = %q, want :8080", cfg.HTTP.Addr)
	}
	if cfg.HTTP.ReadTimeout != DefaultHTTPReadTimeout || cfg.HTTP.WriteTimeout != DefaultHTTPWriteTimeout {
		t.Errorf("HTTP timeouts = %s/%s, want %s/%s",
			cfg.HTTP.ReadTimeout, cfg.HTTP.WriteTimeout, DefaultHTTPReadTimeout, DefaultHTTPWriteTimeout)
	}
	if cfg.HTTP.IdleTimeout != DefaultHTTPIdleTimeout {
		t.Errorf("HTTP.IdleTimeout = %s, want %s", cfg.HTTP.IdleTimeout, DefaultHTTPIdleTimeout)
	}
	if cfg.HTTP.MaxHeaderBytes != DefaultHTTPMaxHeaderBytes {
		t.Errorf("HTTP.MaxHeaderBytes = %d, want %d", cfg.HTTP.MaxHeaderBytes, DefaultHTTPMaxHeaderBytes)
	}
	if cfg.Store.DataDir != "data" {
		t.Errorf("Store.DataDir = %q, want data", cfg.Store.DataDir)
	}
	if cfg.Store.DatabaseURL != "data/clyp.db" {
		t.Errorf("Store.DatabaseURL = %q, want data/clyp.db", cfg.Store.DatabaseURL)
	}
	if cfg.Storage.Driver != "filesystem" {
		t.Errorf("Storage.Driver = %q, want filesystem", cfg.Storage.Driver)
	}
	if cfg.Limits.CodeLength != 7 {
		t.Errorf("CodeLength = %d, want 7", cfg.Limits.CodeLength)
	}
	if cfg.Limits.MaxFileSize != DefaultMaxFileSize {
		t.Errorf("MaxFileSize = %d, want %d", cfg.Limits.MaxFileSize, DefaultMaxFileSize)
	}
	if cfg.Limits.DefaultShareLifetime != DefaultShareLifetime {
		t.Errorf("DefaultShareLifetime = %s, want %s", cfg.Limits.DefaultShareLifetime, DefaultShareLifetime)
	}
	if cfg.CleanupInterval != time.Minute {
		t.Errorf("CleanupInterval = %s, want 1m", cfg.CleanupInterval)
	}
	if cfg.TURN.CredentialLifetime != DefaultTURNCredentialLifetime {
		t.Errorf("TURN.CredentialLifetime = %s, want %s", cfg.TURN.CredentialLifetime, DefaultTURNCredentialLifetime)
	}
}

func TestLoadRejectsNonSixDigitCodeLength(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_CODE_LENGTH", "8")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want rejection of other code lengths")
	}
}

func TestLoadReadsLegacySixAsSevenDigitCodes(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_CODE_LENGTH", "6")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Limits.CodeLength != 7 {
		t.Fatalf("CodeLength = %d, want 7 (six digits plus a check digit)", cfg.Limits.CodeLength)
	}
}

func TestLoadRejectsNonPositiveHTTPTimeouts(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_HTTP_READ_TIMEOUT", "0s")
	t.Setenv("CLYP_HTTP_IDLE_TIMEOUT", "-1m")
	t.Setenv("CLYP_HTTP_MAX_HEADER_BYTES", "0")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want invalid HTTP timeout errors")
	}
}

func TestLoadTURNConfiguration(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_STUN_URLS", "stun:stun.example.test:3478")
	t.Setenv("CLYP_TURN_URLS", "turn:turn.example.test:3478?transport=udp,turns:turn.example.test:5349")
	t.Setenv("CLYP_TURN_SHARED_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("CLYP_TURN_CREDENTIAL_LIFETIME", "5m")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.TURN.STUNURLs) != 1 || cfg.TURN.STUNURLs[0] != "stun:stun.example.test:3478" {
		t.Fatalf("STUN URLs = %#v", cfg.TURN.STUNURLs)
	}
	if len(cfg.TURN.TURNURLs) != 2 || cfg.TURN.CredentialLifetime != 5*time.Minute {
		t.Fatalf("TURN config = %+v", cfg.TURN)
	}
}

func TestLoadRejectsTURNWithoutSecret(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_TURN_URLS", "turn:turn.example.test:3478")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want missing TURN secret error")
	}
}

func TestLoadParsesHumanReadableSizes(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_MAX_FILE_SIZE", "10MB")
	t.Setenv("CLYP_MAX_SHARE_SIZE", "1.5GB")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if got, want := cfg.Limits.MaxFileSize, int64(10<<20); got != want {
		t.Errorf("MaxFileSize = %d, want %d", got, want)
	}
	if got, want := cfg.Limits.MaxShareSize, int64(1.5*float64(1<<30)); got != want {
		t.Errorf("MaxShareSize = %d, want %d", got, want)
	}
}

func TestLoadCloudRequiresDatabaseURL(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_MODE", "cloud")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want missing database URL error")
	}
}

func TestCloudDefaultsToS3AndRequiresConnectionSettings(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_MODE", "cloud")
	t.Setenv("CLYP_DATABASE_URL", "postgres://clyp:secret@localhost:5432/clyp?sslmode=disable")
	t.Setenv("CLYP_CODE_HMAC_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want missing S3 settings")
	}

	t.Setenv("CLYP_S3_ENDPOINT", "http://minio:9000")
	t.Setenv("CLYP_S3_BUCKET", "clyp")
	t.Setenv("CLYP_S3_ACCESS_KEY", "test-access")
	t.Setenv("CLYP_S3_SECRET_KEY", "test-secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() with S3 settings error = %v", err)
	}
	if cfg.Storage.Driver != "s3" {
		t.Errorf("Storage.Driver = %q, want s3", cfg.Storage.Driver)
	}
	if cfg.Storage.S3Endpoint != "http://minio:9000" || cfg.Storage.S3Bucket != "clyp" {
		t.Errorf("Storage S3 settings = %+v", cfg.Storage)
	}
}

func TestLoadRejectsInvalidMode(t *testing.T) {
	clearEnv(t)
	t.Setenv("CLYP_MODE", "edge")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want invalid mode error")
	}
}

func TestParseByteSize(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want int64
	}{
		{name: "plain bytes", raw: "4096", want: 4096},
		{name: "bytes suffix", raw: "4096B", want: 4096},
		{name: "kilobytes", raw: "2KB", want: 2 << 10},
		{name: "megabytes", raw: "250MB", want: 250 << 20},
		{name: "gigabytes", raw: "1.5GB", want: int64(1.5 * float64(1<<30))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseByteSize(tt.raw)
			if err != nil {
				t.Fatalf("parseByteSize(%q) error = %v", tt.raw, err)
			}
			if got != tt.want {
				t.Errorf("parseByteSize(%q) = %d, want %d", tt.raw, got, tt.want)
			}
		})
	}

	if _, err := parseByteSize("-1MB"); err == nil {
		t.Error("parseByteSize(-1MB) error = nil, want error")
	}
}

func TestLoadLANDefaultsOnInLocalMode(t *testing.T) {
	clearEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LAN.Announce || !cfg.LAN.MDNS || cfg.LAN.MDNSName != "clyp" {
		t.Fatalf("LAN = %+v, want announce and mDNS on as clyp", cfg.LAN)
	}
	if cfg.HTTP.TLSSelfSigned || cfg.HTTP.TLSCertFile != "" {
		t.Fatalf("TLS must be off by default: %+v", cfg.HTTP)
	}
}

// validCloudEnv is the minimum environment for a cloud config that loads.
func validCloudEnv() map[string]string {
	return map[string]string{
		"CLYP_MODE": "cloud", "CLYP_DATABASE_URL": "postgres://x",
		"CLYP_S3_ENDPOINT": "http://minio:9000", "CLYP_S3_BUCKET": "b", "CLYP_S3_ACCESS_KEY": "a", "CLYP_S3_SECRET_KEY": "s",
		"CLYP_CODE_HMAC_KEY": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
}

func withEnv(base map[string]string, extra map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestLoadLANSettingsAreValidated(t *testing.T) {
	cases := map[string]struct {
		env  map[string]string
		want string
	}{
		"bad mDNS name":             {map[string]string{"CLYP_MDNS_NAME": "my clyp.local"}, "CLYP_MDNS_NAME"},
		"cert without key":          {map[string]string{"CLYP_TLS_CERT_FILE": "cert.pem"}, "must be set together"},
		"self-signed with files":    {map[string]string{"CLYP_TLS_SELF_SIGNED": "true", "CLYP_TLS_CERT_FILE": "c.pem", "CLYP_TLS_KEY_FILE": "k.pem"}, "cannot be combined"},
		"mDNS in cloud mode":        {withEnv(validCloudEnv(), map[string]string{"CLYP_MDNS": "true"}), "only available in local mode"},
		"self-signed in cloud mode": {withEnv(validCloudEnv(), map[string]string{"CLYP_TLS_SELF_SIGNED": "true"}), "only available in local mode"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("CLYP_CODE_HMAC_KEY", "")
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestLoadCloudLeavesLANOff(t *testing.T) {
	clearEnv(t)
	for key, value := range validCloudEnv() {
		t.Setenv(key, value)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LAN.Announce || cfg.LAN.MDNS {
		t.Fatalf("cloud LAN = %+v, want off", cfg.LAN)
	}
}
