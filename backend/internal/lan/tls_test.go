package lan

import (
	"crypto/x509"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSelfSignedCertificateIsReusedUntilItNoLongerFits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	hosts := []string{"localhost", "clyp.local"}
	ips := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.168.1.23")}

	first, err := SelfSignedCertificate(dir, hosts, ips, now)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Created || first.Fingerprint == "" {
		t.Fatalf("first = %+v, want a new certificate", first)
	}
	leaf, err := x509.ParseCertificate(first.Certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := leaf.VerifyHostname("clyp.local"); err != nil {
		t.Fatal(err)
	}
	if err := leaf.VerifyHostname("192.168.1.23"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, keyFileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v (%v), want 0600", info.Mode().Perm(), err)
	}

	again, err := SelfSignedCertificate(dir, hosts, ips[:1], now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if again.Created || again.Fingerprint != first.Fingerprint {
		t.Fatal("a certificate that still covers every name must be reused")
	}

	moved, err := SelfSignedCertificate(dir, hosts, append(ips, netip.MustParseAddr("10.0.0.5")), now.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !moved.Created || moved.Fingerprint == first.Fingerprint {
		t.Fatal("a new LAN address must produce a new certificate")
	}

	late, err := SelfSignedCertificate(dir, hosts, ips, now.Add(340*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !late.Created {
		t.Fatal("a certificate within 30 days of expiry must be renewed")
	}
}
