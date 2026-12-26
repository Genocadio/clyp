package access

import (
	"clyp.app/backend/internal/damm"
	"errors"
	"strings"
	"testing"
)

func testKeys() map[int][]byte {
	return map[int][]byte{
		1: []byte("0123456789abcdef0123456789abcdef"),
		2: []byte("abcdef0123456789abcdef0123456789"),
	}
}

func TestCodeManagerGenerate(t *testing.T) {
	manager, err := NewCodeManager(8, 2, testKeys())
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}

	code, lookup, err := manager.Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if len(code) != 8 {
		t.Errorf("code length = %d, want 8", len(code))
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			t.Errorf("code = %q, want digits only", code)
			break
		}
	}
	if lookup.Version != 2 {
		t.Errorf("lookup version = %d, want 2", lookup.Version)
	}
	if len(lookup.Hash) != 64 {
		t.Errorf("lookup hash length = %d, want 64", len(lookup.Hash))
	}

	other, _, err := manager.Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if code == other {
		t.Error("Generate() returned duplicate codes")
	}
}

func TestCodeManagerLookupsAcrossKeyRotation(t *testing.T) {
	keys := testKeys()
	oldManager, err := NewCodeManager(8, 1, keys)
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}
	code, oldLookup, err := oldManager.Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}

	rotated, err := NewCodeManager(8, 2, keys)
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}
	lookups, err := rotated.Lookups(code)
	if err != nil {
		t.Fatalf("Lookups() error = %v", err)
	}
	if len(lookups) != 2 {
		t.Fatalf("len(Lookups()) = %d, want 2", len(lookups))
	}
	if lookups[0].Version != 2 {
		t.Errorf("first lookup version = %d, want current version 2", lookups[0].Version)
	}
	if lookups[1] != oldLookup {
		t.Errorf("previous lookup = %+v, want %+v", lookups[1], oldLookup)
	}
}

func TestSixDigitCodeManagerAcceptsLegacyEightDigitLookups(t *testing.T) {
	manager, err := NewCodeManager(6, 1, testKeys())
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}
	if _, err := manager.Lookups("12345678"); err != nil {
		t.Fatalf("Lookups(legacy code) error = %v", err)
	}
}

func TestCodeManagerRejectsInvalidCode(t *testing.T) {
	manager, err := NewCodeManager(8, 1, testKeys())
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}

	for _, code := range []string{"", "1234567", "123456789", "1234abcd"} {
		t.Run(code, func(t *testing.T) {
			if _, err := manager.Lookups(code); !errors.Is(err, ErrInvalidCode) {
				t.Errorf("Lookups(%q) error = %v, want ErrInvalidCode", code, err)
			}
		})
	}
}

func TestCodeManagerTrimsWhitespace(t *testing.T) {
	manager, err := NewCodeManager(8, 1, testKeys())
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}

	lookups, err := manager.Lookups(" 12345678 ")
	if err != nil {
		t.Fatalf("Lookups(trimmed) error = %v", err)
	}
	if len(lookups) == 0 {
		t.Fatal("Lookups(trimmed) returned no lookups")
	}
}

func TestNewCodeManagerValidation(t *testing.T) {
	keys := testKeys()

	tests := []struct {
		name    string
		length  int
		current int
		keys    map[int][]byte
	}{
		{name: "short length", length: 5, current: 1, keys: keys},
		{name: "long length", length: 13, current: 1, keys: keys},
		{name: "no keys", length: 8, current: 1, keys: nil},
		{name: "missing current", length: 8, current: 3, keys: keys},
		{name: "short key", length: 8, current: 1, keys: map[int][]byte{1: []byte("short")}},
		{name: "zero version", length: 8, current: 0, keys: map[int][]byte{0: []byte("0123456789abcdef")}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewCodeManager(tt.length, tt.current, tt.keys); err == nil {
				t.Error("NewCodeManager() error = nil, want error")
			}
		})
	}
}

func TestCodeLookupDoesNotContainRawCode(t *testing.T) {
	manager, err := NewCodeManager(8, 1, testKeys())
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}
	code, lookup, err := manager.Generate()
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if strings.Contains(lookup.Hash, code) {
		t.Error("lookup hash contains the raw code")
	}
}

func TestSevenDigitCodesCarryACheckDigit(t *testing.T) {
	manager, err := NewCodeManager(7, 1, testKeys())
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}
	for i := 0; i < 50; i++ {
		code, lookup, err := manager.Generate()
		if err != nil || len(code) != 7 || !damm.Valid(code) {
			t.Fatalf("Generate() = %q, %v; want seven digits with a valid check digit", code, err)
		}
		lookups, err := manager.Lookups(code)
		if err != nil || lookups[0] != lookup {
			t.Fatalf("Lookups(%q) = %v, %v", code, lookups, err)
		}
	}
	// A seven-digit code with a wrong check digit is a typo, not a code.
	if _, err := manager.Lookups("1234567"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("Lookups(bad check digit) error = %v, want ErrInvalidCode", err)
	}
	// Codes issued before the check digit still resolve.
	for _, legacy := range []string{"123456", "12345678"} {
		if _, err := manager.Lookups(legacy); err != nil {
			t.Fatalf("Lookups(legacy %q) error = %v", legacy, err)
		}
	}
	if _, err := manager.LookupValue("123456"); !errors.Is(err, ErrInvalidCode) {
		t.Fatal("LookupValue accepted a code without a check digit")
	}
}
