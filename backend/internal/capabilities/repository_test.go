package capabilities

import (
	"errors"
	"testing"
	"time"
)

func testNow() time.Time {
	return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
}

func TestIssue(t *testing.T) {
	now := testNow()
	usesLeft := 3
	issued, err := Issue(
		"shr_test",
		KindManagement,
		[]Permission{PermissionManage, PermissionClose},
		now,
		now.Add(2*time.Hour),
		&usesLeft,
	)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	if issued.Token == "" {
		t.Fatal("Issue().Token is empty")
	}
	if len(issued.Token) <= len(TokenPrefix) || issued.Token[:len(TokenPrefix)] != TokenPrefix {
		t.Errorf("Issue().Token = %q, want %q prefix", issued.Token, TokenPrefix)
	}
	if issued.Capability.TokenHash != HashToken(issued.Token) {
		t.Error("Issue() token hash does not match token")
	}
	if err := issued.Capability.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
	if !issued.Capability.Has(PermissionManage) {
		t.Error("issued capability does not grant manage")
	}
	if issued.Capability.Has(PermissionDownload) {
		t.Error("issued capability unexpectedly grants download")
	}
	if !issued.Capability.Active(now) {
		t.Error("issued capability is not active at creation")
	}
	if issued.Capability.Active(now.Add(3 * time.Hour)) {
		t.Error("issued capability active after expiry")
	}
}

func TestIssueRejectsInvalidInput(t *testing.T) {
	now := testNow()

	if _, err := Issue("shr_test", Kind("bogus"), []Permission{PermissionView}, now, now.Add(time.Hour), nil); !errors.Is(err, ErrInvalidCapability) {
		t.Errorf("Issue(unknown kind) error = %v, want ErrInvalidCapability", err)
	}
	if _, err := Issue("shr_test", KindManagement, nil, now, now.Add(time.Hour), nil); !errors.Is(err, ErrInvalidCapability) {
		t.Errorf("Issue(no permissions) error = %v, want ErrInvalidCapability", err)
	}
	if _, err := Issue("shr_test", KindManagement, []Permission{PermissionView}, now, now, nil); !errors.Is(err, ErrInvalidCapability) {
		t.Errorf("Issue(zero lifetime) error = %v, want ErrInvalidCapability", err)
	}
	negative := -1
	if _, err := Issue("shr_test", KindManagement, []Permission{PermissionView}, now, now.Add(time.Hour), &negative); !errors.Is(err, ErrInvalidCapability) {
		t.Errorf("Issue(negative uses) error = %v, want ErrInvalidCapability", err)
	}
}

func TestCapabilityValidate(t *testing.T) {
	now := testNow()
	valid := Capability{
		ID:          "cap_test",
		ShareID:     "shr_test",
		Kind:        KindRecipient,
		Permissions: []Permission{PermissionView},
		CreatedAt:   now,
		ExpiresAt:   now.Add(time.Hour),
	}

	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*Capability)
	}{
		{name: "missing id", mutate: func(c *Capability) { c.ID = "" }},
		{name: "missing share", mutate: func(c *Capability) { c.ShareID = "" }},
		{name: "unknown kind", mutate: func(c *Capability) { c.Kind = "bogus" }},
		{name: "no permissions", mutate: func(c *Capability) { c.Permissions = nil }},
		{name: "unknown permission", mutate: func(c *Capability) { c.Permissions = []Permission{"bogus"} }},
		{name: "duplicate permission", mutate: func(c *Capability) {
			c.Permissions = []Permission{PermissionView, PermissionView}
		}},
		{name: "missing created", mutate: func(c *Capability) { c.CreatedAt = time.Time{} }},
		{name: "missing expiry", mutate: func(c *Capability) { c.ExpiresAt = time.Time{} }},
		{name: "expiry before created", mutate: func(c *Capability) { c.ExpiresAt = c.CreatedAt }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			capability := valid
			tt.mutate(&capability)
			if err := capability.Validate(); !errors.Is(err, ErrInvalidCapability) {
				t.Errorf("Validate() error = %v, want ErrInvalidCapability", err)
			}
		})
	}
}
