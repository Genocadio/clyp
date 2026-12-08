package capabilities

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"
)

// Kind identifies the purpose of a scoped capability.
type Kind string

const (
	KindManagement  Kind = "management"
	KindRecipient   Kind = "recipient"
	KindParticipant Kind = "participant"
	KindUpload      Kind = "upload"
	KindDownload    Kind = "download"
	KindPairing     Kind = "pairing"
)

// Permission is a single action a capability may authorize.
type Permission string

const (
	PermissionView     Permission = "view"
	PermissionDownload Permission = "download"
	PermissionUpload   Permission = "upload"
	PermissionEdit     Permission = "edit"
	PermissionDelete   Permission = "delete"
	PermissionInvite   Permission = "invite"
	PermissionManage   Permission = "manage"
	PermissionClose    Permission = "close"
)

var validKinds = map[Kind]struct{}{
	KindManagement:  {},
	KindRecipient:   {},
	KindParticipant: {},
	KindUpload:      {},
	KindDownload:    {},
	KindPairing:     {},
}

var validPermissions = map[Permission]struct{}{
	PermissionView:     {},
	PermissionDownload: {},
	PermissionUpload:   {},
	PermissionEdit:     {},
	PermissionDelete:   {},
	PermissionInvite:   {},
	PermissionManage:   {},
	PermissionClose:    {},
}

// TokenPrefix marks opaque capability tokens so accidental leakage is easier to
// recognize. The prefix is not authorization.
const TokenPrefix = "clyp_"

// Capability is a scoped grant for a share. Internal IDs are never secrets;
// TokenHash is the only stored form of the bearer token.
type Capability struct {
	ID          string
	ShareID     string
	Kind        Kind
	Permissions []Permission
	TokenHash   [32]byte
	CreatedAt   time.Time
	ExpiresAt   time.Time
	UsesLeft    *int
	RevokedAt   *time.Time
}

// Valid reports whether k is a known capability kind.
func (k Kind) Valid() bool {
	_, ok := validKinds[k]
	return ok
}

// Valid reports whether p is a known permission.
func (p Permission) Valid() bool {
	_, ok := validPermissions[p]
	return ok
}

// Has reports whether the capability grants p.
func (c Capability) Has(p Permission) bool {
	for _, granted := range c.Permissions {
		if granted == p {
			return true
		}
	}
	return false
}

// Active reports whether the capability may be used at time now.
func (c Capability) Active(now time.Time) bool {
	if c.RevokedAt != nil {
		return false
	}
	if !now.Before(c.ExpiresAt) {
		return false
	}
	return c.UsesLeft == nil || *c.UsesLeft > 0
}

// GenerateToken returns a new high-entropy bearer token and its SHA-256 hash.
// Only the hash should be persisted.
func GenerateToken() (string, [32]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", [32]byte{}, fmt.Errorf("generate capability token: %w", err)
	}

	token := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	return token, HashToken(token), nil
}

// HashToken returns the stored lookup form of a bearer token.
func HashToken(token string) [32]byte {
	return sha256.Sum256([]byte(token))
}
