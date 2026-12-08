// Package id generates opaque identifiers for domain records.
package id

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"
)

var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// New returns a prefixed, URL-safe identifier built from 128 bits of
// cryptographic randomness, for example "shr_4f3...". Identifiers are not
// secrets; capability and access tokens are handled separately.
func New(prefix string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}

	encoded := strings.ToLower(encoding.EncodeToString(raw[:]))
	if prefix == "" {
		return encoded, nil
	}
	return prefix + "_" + encoded, nil
}

// MustNew is New for call sites where a random source failure is unrecoverable
// and should panic.
func MustNew(prefix string) string {
	value, err := New(prefix)
	if err != nil {
		panic(err)
	}
	return value
}
