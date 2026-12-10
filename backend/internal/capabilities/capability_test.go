package capabilities

import (
	"strings"
	"testing"
	"time"
)

func TestGenerateToken(t *testing.T) {
	first, firstHash, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() error = %v", err)
	}
	second, secondHash, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() error = %v", err)
	}

	if !strings.HasPrefix(first, TokenPrefix) {
		t.Errorf("token = %q, want prefix %q", first, TokenPrefix)
	}
	if len(first) != len(TokenPrefix)+43 {
		t.Errorf("token length = %d, want %d", len(first), len(TokenPrefix)+43)
	}
	if first == second {
		t.Error("GenerateToken() returned duplicate tokens")
	}
	if firstHash == secondHash {
		t.Error("GenerateToken() returned duplicate hashes")
	}
	if got := HashToken(first); got != firstHash {
		t.Error("HashToken(token) did not match GenerateToken hash")
	}
}

func TestCapabilityActive(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	uses := 1
	zero := 0
	revoked := now.Add(-time.Minute)

	tests := []struct {
		name string
		cap  Capability
		want bool
	}{
		{
			name: "active until expiry",
			cap:  Capability{ExpiresAt: now.Add(time.Minute)},
			want: true,
		},
		{
			name: "expired",
			cap:  Capability{ExpiresAt: now},
			want: false,
		},
		{
			name: "has uses left",
			cap:  Capability{ExpiresAt: now.Add(time.Minute), UsesLeft: &uses},
			want: true,
		},
		{
			name: "no uses left",
			cap:  Capability{ExpiresAt: now.Add(time.Minute), UsesLeft: &zero},
			want: false,
		},
		{
			name: "revoked",
			cap:  Capability{ExpiresAt: now.Add(time.Minute), RevokedAt: &revoked},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cap.Active(now); got != tt.want {
				t.Errorf("Active() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCapabilityHas(t *testing.T) {
	cap := Capability{Permissions: []Permission{PermissionView, PermissionDownload}}
	if !cap.Has(PermissionView) {
		t.Error("Has(view) = false, want true")
	}
	if !cap.Has(PermissionDownload) {
		t.Error("Has(download) = false, want true")
	}
	if cap.Has(PermissionManage) {
		t.Error("Has(manage) = true, want false")
	}
}

func TestKindsAndPermissionsValidate(t *testing.T) {
	for _, kind := range []Kind{KindManagement, KindRecipient, KindParticipant, KindUpload, KindDownload, KindPairing} {
		if !kind.Valid() {
			t.Errorf("%q.Valid() = false, want true", kind)
		}
	}
	if Kind("root").Valid() {
		t.Error(`Kind("root").Valid() = true, want false`)
	}

	for _, permission := range []Permission{
		PermissionView, PermissionDownload, PermissionUpload, PermissionEdit,
		PermissionDelete, PermissionInvite, PermissionManage, PermissionClose,
	} {
		if !permission.Valid() {
			t.Errorf("%q.Valid() = false, want true", permission)
		}
	}
	if Permission("admin").Valid() {
		t.Error(`Permission("admin").Valid() = true, want false`)
	}
}
