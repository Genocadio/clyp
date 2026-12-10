// Package turn issues short-lived credentials for TURN REST deployments.
package turn

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

var (
	ErrUnavailable     = errors.New("turn: credential issuance is not configured")
	ErrInvalidTransfer = errors.New("turn: transfer is invalid or expired")
)

type Config struct {
	STUNURLs           []string
	TURNURLs           []string
	SharedSecret       string
	CredentialLifetime time.Duration
}

type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

type Issuer struct {
	config Config
	now    func() time.Time
}

func NewIssuer(config Config, now func() time.Time) *Issuer {
	if now == nil {
		now = time.Now
	}
	return &Issuer{config: config, now: now}
}

func (i *Issuer) SupportsRelayOnly() bool {
	return len(i.config.TURNURLs) > 0 && len(i.config.SharedSecret) >= 16 &&
		i.config.CredentialLifetime > 0
}

func (i *Issuer) Configured() bool {
	return len(i.config.STUNURLs) > 0 || len(i.config.TURNURLs) > 0
}

// Issue creates TURN REST credentials scoped by transfer-specific username
// and the earlier of the configured TTL and the transfer expiry.
func (i *Issuer) Issue(transferID string, transferExpiresAt time.Time) ([]ICEServer, error) {
	return i.IssueWithPolicy(transferID, transferExpiresAt, false)
}

func (i *Issuer) IssueWithPolicy(transferID string, transferExpiresAt time.Time, relayOnly bool) ([]ICEServer, error) {
	if transferID == "" || strings.ContainsAny(transferID, ":\r\n\t ") || transferExpiresAt.IsZero() {
		return nil, ErrInvalidTransfer
	}
	now := i.now().UTC()
	if !now.Before(transferExpiresAt) {
		return nil, ErrInvalidTransfer
	}
	if len(i.config.TURNURLs) == 0 && (relayOnly || len(i.config.STUNURLs) == 0) {
		return nil, ErrUnavailable
	}
	servers := make([]ICEServer, 0, 2)
	if len(i.config.STUNURLs) > 0 {
		servers = append(servers, ICEServer{URLs: append([]string(nil), i.config.STUNURLs...)})
	}
	if len(i.config.TURNURLs) == 0 {
		return servers, nil
	}
	if len(i.config.SharedSecret) < 16 || i.config.CredentialLifetime <= 0 {
		return nil, ErrUnavailable
	}
	expiresAt := now.Add(i.config.CredentialLifetime)
	if transferExpiresAt.Before(expiresAt) {
		expiresAt = transferExpiresAt
	}
	username := strconv.FormatInt(expiresAt.Unix(), 10) + ":" + transferID
	mac := hmac.New(sha1.New, []byte(i.config.SharedSecret))
	_, _ = mac.Write([]byte(username))
	credential := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	servers = append(servers, ICEServer{
		URLs:       append([]string(nil), i.config.TURNURLs...),
		Username:   username,
		Credential: credential,
	})
	return servers, nil
}
