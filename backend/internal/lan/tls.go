package lan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	selfSignedLifetime = 365 * 24 * time.Hour
	// Renew early, so a running server is not left with an expired certificate.
	selfSignedRenewBefore = 30 * 24 * time.Hour
	certFileName          = "self-signed.crt"
	keyFileName           = "self-signed.key"
)

// SelfSigned is a certificate for HTTPS on the LAN.
type SelfSigned struct {
	Certificate tls.Certificate
	// Fingerprint is the SHA-256 of the certificate, shown at startup so it can
	// be compared with what the browser's warning page displays.
	Fingerprint string
	Created     bool
}

// SelfSignedCertificate loads the certificate kept in dir, or creates a new one
// when it is missing, expiring, or does not cover every host and IP. Keeping it
// on disk means browsers only warn once per device, not after every restart.
func SelfSignedCertificate(dir string, hosts []string, ips []netip.Addr, now time.Time) (SelfSigned, error) {
	certPath := filepath.Join(dir, certFileName)
	keyPath := filepath.Join(dir, keyFileName)
	if existing, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		if leaf, err := x509.ParseCertificate(existing.Certificate[0]); err == nil && covers(leaf, hosts, ips, now) {
			return SelfSigned{Certificate: existing, Fingerprint: fingerprint(leaf.Raw)}, nil
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return SelfSigned{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return SelfSigned{}, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Clyp local server", Organization: []string{"Clyp"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(selfSignedLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              slices.Clone(hosts),
	}
	for _, ip := range ips {
		template.IPAddresses = append(template.IPAddresses, net.IP(ip.AsSlice()))
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return SelfSigned{}, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return SelfSigned{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SelfSigned{}, err
	}
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return SelfSigned{}, err
	}
	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		return SelfSigned{}, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return SelfSigned{}, err
	}
	return SelfSigned{Certificate: cert, Fingerprint: fingerprint(der), Created: true}, nil
}

func covers(leaf *x509.Certificate, hosts []string, ips []netip.Addr, now time.Time) bool {
	if now.Before(leaf.NotBefore) || now.Add(selfSignedRenewBefore).After(leaf.NotAfter) {
		return false
	}
	for _, host := range hosts {
		if !slices.ContainsFunc(leaf.DNSNames, func(name string) bool { return strings.EqualFold(name, host) }) {
			return false
		}
	}
	for _, ip := range ips {
		if !slices.ContainsFunc(leaf.IPAddresses, func(certIP net.IP) bool { return certIP.Equal(net.IP(ip.AsSlice())) }) {
			return false
		}
	}
	return true
}

func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("lan: save %s: %w", filepath.Base(path), err)
	}
	return nil
}
