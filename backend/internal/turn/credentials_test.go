package turn

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestIssueUsesTransferScopedShortLivedCredential(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	issuer := NewIssuer(Config{
		STUNURLs:           []string{"stun:stun.example.test:3478"},
		TURNURLs:           []string{"turn:turn.example.test:3478?transport=udp"},
		SharedSecret:       "test-secret-at-least-16-chars",
		CredentialLifetime: 10 * time.Minute,
	}, func() time.Time { return now })

	servers, err := issuer.Issue("trf_123", now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if len(servers) != 2 || servers[0].Username != "" || servers[1].Username == "" {
		t.Fatalf("ICE servers = %+v", servers)
	}
	usernameParts := strings.SplitN(servers[1].Username, ":", 2)
	if len(usernameParts) != 2 || usernameParts[1] != "trf_123" {
		t.Fatalf("username = %q, want transfer-scoped username", servers[1].Username)
	}
	expires, err := strconv.ParseInt(usernameParts[0], 10, 64)
	if err != nil || expires != now.Add(3*time.Minute).Unix() {
		t.Fatalf("credential expiry = %q, want transfer expiry", usernameParts[0])
	}
	mac := hmac.New(sha1.New, []byte("test-secret-at-least-16-chars"))
	_, _ = mac.Write([]byte(servers[1].Username))
	if servers[1].Credential != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("credential does not match TURN REST HMAC")
	}
}

func TestIssueRejectsExpiredAndUnconfiguredTransfers(t *testing.T) {
	now := time.Now().UTC()
	issuer := NewIssuer(Config{TURNURLs: []string{"turn:turn.example.test:3478"}}, func() time.Time { return now })
	if _, err := issuer.Issue("trf_test", now); err != ErrInvalidTransfer {
		t.Fatalf("Issue(expired) error = %v, want ErrInvalidTransfer", err)
	}
	if _, err := issuer.Issue("trf_test", now.Add(time.Minute)); err != ErrUnavailable {
		t.Fatalf("Issue(unconfigured secret) error = %v, want ErrUnavailable", err)
	}
}
