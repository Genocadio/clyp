package damm

import (
	"strconv"
	"testing"
)

func TestKnownVector(t *testing.T) {
	// The worked example from Damm's thesis and Wikipedia: 572 -> 4.
	if got, ok := CheckDigit("572"); !ok || got != '4' {
		t.Fatalf("CheckDigit(572) = %q, %v; want '4'", got, ok)
	}
	if !Valid("5724") || Valid("5723") {
		t.Fatal("Valid() disagrees with the known vector")
	}
}

func TestCatchesSingleErrorsAndAdjacentTranspositions(t *testing.T) {
	for n := 100000; n < 1000000; n += 7919 { // a spread of six-digit codes
		code, ok := Append(strconv.Itoa(n))
		if !ok || len(code) != 7 || !Valid(code) {
			t.Fatalf("Append(%d) = %q", n, code)
		}
		b := []byte(code)
		for i := range b {
			orig := b[i]
			for d := byte('0'); d <= '9'; d++ {
				if d == orig {
					continue
				}
				b[i] = d
				if Valid(string(b)) {
					t.Fatalf("single error %q -> %q not caught", code, b)
				}
			}
			b[i] = orig
		}
		for i := 0; i+1 < len(b); i++ {
			if b[i] == b[i+1] {
				continue
			}
			b[i], b[i+1] = b[i+1], b[i]
			if Valid(string(b)) {
				t.Fatalf("transposition %q -> %q not caught", code, b)
			}
			b[i], b[i+1] = b[i+1], b[i]
		}
	}
}

func TestRejectsNonDigits(t *testing.T) {
	for _, bad := range []string{"", "1", "12a4", " 5724", "５７２４"} {
		if Valid(bad) {
			t.Errorf("Valid(%q) = true", bad)
		}
	}
	if _, ok := CheckDigit(""); ok {
		t.Error("CheckDigit(\"\") ok")
	}
	if _, ok := Append("12x"); ok {
		t.Error("Append(12x) ok")
	}
}
