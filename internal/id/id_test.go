package id

import (
	"regexp"
	"testing"
)

func TestNew(t *testing.T) {
	first, err := New("shr")
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	second, err := New("shr")
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	pattern := regexp.MustCompile(`^shr_[a-z2-7]{26}$`)
	if !pattern.MatchString(first) {
		t.Errorf("New() = %q, want prefix plus 26 base32 characters", first)
	}
	if first == second {
		t.Errorf("New() returned duplicate value %q", first)
	}
}

func TestNewWithoutPrefix(t *testing.T) {
	value, err := New("")
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if regexp.MustCompile(`^[a-z2-7]{26}$`).MatchString(value) == false {
		t.Errorf("New(\"\") = %q, want 26 base32 characters", value)
	}
}

func TestMustNew(t *testing.T) {
	if value := MustNew("itm"); len(value) != len("itm_")+26 {
		t.Errorf("MustNew() = %q, want prefixed identifier", value)
	}
}
