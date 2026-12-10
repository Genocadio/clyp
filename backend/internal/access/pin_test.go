package access

import (
	"errors"
	"strings"
	"testing"
)

func fastPINParams() PINParams {
	return PINParams{
		Memory:      8 * 1024,
		Time:        1,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	}
}

func TestHashAndVerifyPIN(t *testing.T) {
	encoded, err := HashPIN("4821", fastPINParams())
	if err != nil {
		t.Fatalf("HashPIN() error = %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$") {
		t.Errorf("HashPIN() = %q, want Argon2id PHC string", encoded)
	}

	ok, err := VerifyPIN("4821", encoded)
	if err != nil {
		t.Fatalf("VerifyPIN() error = %v", err)
	}
	if !ok {
		t.Error("VerifyPIN(correct) = false, want true")
	}

	ok, err = VerifyPIN("0000", encoded)
	if err != nil {
		t.Fatalf("VerifyPIN() error = %v", err)
	}
	if ok {
		t.Error("VerifyPIN(wrong) = true, want false")
	}
}

func TestHashPINUsesRandomSalt(t *testing.T) {
	params := fastPINParams()
	first, err := HashPIN("4821", params)
	if err != nil {
		t.Fatalf("HashPIN() error = %v", err)
	}
	second, err := HashPIN("4821", params)
	if err != nil {
		t.Fatalf("HashPIN() error = %v", err)
	}
	if first == second {
		t.Error("HashPIN() produced identical hashes, want random salts")
	}
}

func TestHashPINValidation(t *testing.T) {
	params := fastPINParams()

	if _, err := HashPIN("123", params); err == nil {
		t.Error("HashPIN(short) error = nil, want error")
	}
	if _, err := HashPIN(strings.Repeat("a", 129), params); err == nil {
		t.Error("HashPIN(long) error = nil, want error")
	}

	badParams := params
	badParams.Memory = 1024
	if _, err := HashPIN("4821", badParams); err == nil {
		t.Error("HashPIN(weak memory) error = nil, want error")
	}
}

func TestVerifyPINRejectsMalformedHash(t *testing.T) {
	encoded, err := HashPIN("4821", fastPINParams())
	if err != nil {
		t.Fatalf("HashPIN() error = %v", err)
	}

	for _, malformed := range []string{
		"",
		"not-a-hash",
		"$argon2i$v=19$m=8192,t=1,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=18$m=8192,t=1,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=999999,t=1,p=1$c2FsdA$aGFzaA",
		strings.Replace(encoded, "$argon2id$", "$argon2i$", 1),
	} {
		if _, err := VerifyPIN("4821", malformed); !errors.Is(err, ErrInvalidPINHash) {
			t.Errorf("VerifyPIN(%q) error = %v, want ErrInvalidPINHash", malformed, err)
		}
	}
}

func TestDefaultPINParams(t *testing.T) {
	if err := DefaultPINParams().validate(); err != nil {
		t.Errorf("DefaultPINParams().validate() error = %v", err)
	}
}
