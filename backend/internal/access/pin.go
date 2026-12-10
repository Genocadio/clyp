package access

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// ErrInvalidPINHash is returned when a stored PIN hash is malformed.
var ErrInvalidPINHash = errors.New("access: invalid PIN hash")

// PINParams controls Argon2id PIN hashing. PINs are low-entropy credentials and
// must be rate limited; hashing does not turn a PIN into a strong secret.
type PINParams struct {
	Memory      uint32
	Time        uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

// DefaultPINParams are the server-side PIN hashing defaults. They are
// independent of client-side passphrase derivation.
func DefaultPINParams() PINParams {
	return PINParams{
		Memory:      64 * 1024,
		Time:        3,
		Parallelism: 2,
		SaltLength:  16,
		KeyLength:   32,
	}
}

func (p PINParams) validate() error {
	switch {
	case p.Memory < 8*1024 || p.Memory > 256*1024:
		return fmt.Errorf("access: PIN memory cost %d is outside the supported range", p.Memory)
	case p.Time < 1 || p.Time > 10:
		return fmt.Errorf("access: PIN time cost %d is outside the supported range", p.Time)
	case p.Parallelism < 1 || p.Parallelism > 8:
		return fmt.Errorf("access: PIN parallelism %d is outside the supported range", p.Parallelism)
	case p.SaltLength < 8 || p.SaltLength > 32:
		return fmt.Errorf("access: PIN salt length %d is outside the supported range", p.SaltLength)
	case p.KeyLength < 16 || p.KeyLength > 64:
		return fmt.Errorf("access: PIN key length %d is outside the supported range", p.KeyLength)
	default:
		return nil
	}
}

// HashPIN returns an Argon2id PHC string for the given PIN.
func HashPIN(pin string, params PINParams) (string, error) {
	if len(pin) < 4 || len(pin) > 128 {
		return "", errors.New("access: PIN must be between 4 and 128 characters")
	}
	if err := params.validate(); err != nil {
		return "", err
	}

	salt := make([]byte, params.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("access: generate PIN salt: %w", err)
	}

	hash := argon2.IDKey(
		[]byte(pin),
		salt,
		params.Time,
		params.Memory,
		params.Parallelism,
		params.KeyLength,
	)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		params.Memory,
		params.Time,
		params.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// VerifyPIN checks a PIN against a stored PHC string. It returns false for a
// mismatch and an error only when the stored hash is unusable.
func VerifyPIN(pin, encoded string) (bool, error) {
	params, salt, expected, err := parsePINHash(encoded)
	if err != nil {
		return false, err
	}

	actual := argon2.IDKey(
		[]byte(pin),
		salt,
		params.Time,
		params.Memory,
		params.Parallelism,
		uint32(len(expected)),
	)
	return subtle.ConstantTimeCompare(actual, expected) == 1, nil
}

func parsePINHash(encoded string) (PINParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return PINParams{}, nil, nil, ErrInvalidPINHash
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return PINParams{}, nil, nil, ErrInvalidPINHash
	}

	var memory, timeCost uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &timeCost, &parallelism); err != nil {
		return PINParams{}, nil, nil, ErrInvalidPINHash
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return PINParams{}, nil, nil, ErrInvalidPINHash
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return PINParams{}, nil, nil, ErrInvalidPINHash
	}

	params := PINParams{
		Memory:      memory,
		Time:        timeCost,
		Parallelism: parallelism,
		SaltLength:  uint32(len(salt)),
		KeyLength:   uint32(len(hash)),
	}
	if err := params.validate(); err != nil {
		return PINParams{}, nil, nil, ErrInvalidPINHash
	}

	return params, salt, hash, nil
}
