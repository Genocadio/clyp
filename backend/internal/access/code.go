// Package access implements recipient authorization: numeric access codes,
// PIN verification, sender approval, and access claims.
//
// GET requests stay idempotent and never consume one-time allowances; explicit
// POST claims do.
package access

import (
	"bytes"
	"clyp.app/backend/internal/damm"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
)

// ErrInvalidCode is returned when a numeric access code is malformed.
var ErrInvalidCode = errors.New("access: invalid numeric code")

// Lookup is an HMAC-derived numeric code lookup value. Raw codes are never
// stored; the key version accompanies the value so keys can be rotated.
type Lookup struct {
	Version int
	Hash    string
}

// CodeManager generates and derives lookups for short numeric access codes.
// Codes are discovery mechanisms, not strong authorization credentials.
type CodeManager struct {
	length  int
	current int
	keys    map[int][]byte
}

// NewCodeManager validates and copies the given HMAC keys. At least one key is
// required and the current version must be present. Keys should be at least 32
// bytes of random data.
func NewCodeManager(length, currentVersion int, keys map[int][]byte) (*CodeManager, error) {
	if length < 6 || length > 12 {
		return nil, fmt.Errorf("access: code length %d must be between 6 and 12", length)
	}
	if len(keys) == 0 {
		return nil, errors.New("access: at least one code HMAC key is required")
	}
	if _, ok := keys[currentVersion]; !ok {
		return nil, fmt.Errorf("access: current code key version %d is missing", currentVersion)
	}

	copied := make(map[int][]byte, len(keys))
	for version, key := range keys {
		if version <= 0 {
			return nil, fmt.Errorf("access: code key version %d must be positive", version)
		}
		if len(key) < 16 {
			return nil, fmt.Errorf("access: code HMAC key version %d is too short", version)
		}
		copied[version] = bytes.Clone(key)
	}

	return &CodeManager{
		length:  length,
		current: currentVersion,
		keys:    copied,
	}, nil
}

// CurrentVersion returns the key version used for newly generated codes.
func (m *CodeManager) CurrentVersion() int {
	return m.current
}

// Generate creates a new random numeric code and its lookup value under the
// current key version. The last digit is a Damm check digit, so clients can
// catch a mistyped code before asking the server.
func (m *CodeManager) Generate() (string, Lookup, error) {
	code := make([]byte, m.length-1)
	for i := range code {
		n, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			return "", Lookup{}, fmt.Errorf("access: generate numeric code: %w", err)
		}
		code[i] = byte('0' + n.Int64())
	}

	value, ok := damm.Append(string(code))
	if !ok {
		return "", Lookup{}, ErrInvalidCode
	}
	return value, m.lookup(value, m.current), nil
}

// Lookups returns the HMAC lookup values for every retained key version,
// current version first. It accepts codes of the configured length with a
// valid check digit (room codes become share access codes, so both use it).
// Six- and eight-digit values remain accepted for codes issued before the
// check digit.
func (m *CodeManager) Lookups(code string) ([]Lookup, error) {
	code = strings.TrimSpace(code)
	if !m.validCode(code) && !validSixDigitCode(code) && !validEightDigitCode(code) {
		return nil, ErrInvalidCode
	}

	versions := make([]int, 0, len(m.keys))
	for version := range m.keys {
		versions = append(versions, version)
	}
	sort.Slice(versions, func(i, j int) bool {
		if versions[i] == m.current {
			return true
		}
		if versions[j] == m.current {
			return false
		}
		return versions[i] > versions[j]
	})

	lookups := make([]Lookup, 0, len(versions))
	for _, version := range versions {
		lookups = append(lookups, m.lookup(code, version))
	}
	return lookups, nil
}

// LookupValue derives the current-version lookup for a reserved room code.
func (m *CodeManager) LookupValue(code string) (Lookup, error) {
	code = strings.TrimSpace(code)
	if !m.validCode(code) {
		return Lookup{}, ErrInvalidCode
	}
	return m.lookup(code, m.current), nil
}

func (m *CodeManager) lookup(code string, version int) Lookup {
	mac := hmac.New(sha256.New, m.keys[version])
	_, _ = mac.Write([]byte(code))
	return Lookup{
		Version: version,
		Hash:    hex.EncodeToString(mac.Sum(nil)),
	}
}

func (m *CodeManager) validCode(code string) bool {
	return len(code) == m.length && damm.Valid(code)
}

func validSixDigitCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

func validEightDigitCode(code string) bool {
	if len(code) != 8 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}
