package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"clyp.app/backend/internal/config"
	"clyp.app/backend/internal/lan"
)

// lanServer holds the HTTPS settings and LAN addresses of a server.
type lanServer struct {
	tlsConfig *tls.Config
	certFile  string
	keyFile   string
	scheme    string
	addrs     []lan.Address
	// fingerprint of a self-signed certificate, shown so it can be checked.
	fingerprint string
}

// prepareLAN loads or creates the TLS certificate and finds the LAN addresses.
func prepareLAN(cfg config.Config, logger *slog.Logger) (lanServer, error) {
	s := lanServer{scheme: "http"}
	if cfg.Mode == config.ModeLocal {
		addrs, err := lan.Addresses()
		if err != nil {
			logger.Warn("could not list network interfaces", "error", err)
		}
		s.addrs = addrs
	}
	switch {
	case cfg.HTTP.TLSCertFile != "":
		s.scheme, s.certFile, s.keyFile = "https", cfg.HTTP.TLSCertFile, cfg.HTTP.TLSKeyFile
		s.tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	case cfg.HTTP.TLSSelfSigned:
		hosts := []string{"localhost"}
		if cfg.LAN.MDNS {
			hosts = append(hosts, cfg.LAN.MDNSName+".local")
		}
		ips := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}
		for _, addr := range s.addrs {
			ips = append(ips, addr.IP())
		}
		cert, err := lan.SelfSignedCertificate(filepath.Join(cfg.Store.DataDir, "tls"), hosts, ips, time.Now())
		if err != nil {
			return lanServer{}, fmt.Errorf("self-signed certificate: %w", err)
		}
		if cert.Created {
			logger.Info("created self-signed certificate", "fingerprint", cert.Fingerprint)
		}
		s.scheme, s.fingerprint = "https", cert.Fingerprint
		s.tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert.Certificate}}
	}
	return s, nil
}

// serve runs the server on an open listener, with HTTPS when configured.
func (s lanServer) serve(server *http.Server, listener net.Listener) error {
	if s.scheme == "https" {
		return server.ServeTLS(listener, s.certFile, s.keyFile)
	}
	return server.Serve(listener)
}

// startLAN prints how other devices reach the server and starts the mDNS
// responder. It does nothing in cloud mode or when only loopback is bound. The
// returned func waits (briefly) for the mDNS goodbye after ctx ends.
func startLAN(ctx context.Context, cfg config.Config, s lanServer, logger *slog.Logger) (wait func()) {
	wait = func() {}
	if cfg.Mode != config.ModeLocal || !lan.Reachable(cfg.HTTP.Addr, s.addrs) {
		return wait
	}
	port, _ := lan.ListenPort(cfg.HTTP.Addr)
	urls := lan.URLs(cfg.HTTP.Addr, s.scheme, "", s.addrs)

	var mdnsURL string
	if cfg.LAN.MDNS {
		responder := lan.NewResponder(cfg.LAN.MDNSName, port, s.scheme == "https", "", func() []lan.Address {
			addrs, err := lan.Addresses()
			if err != nil {
				return s.addrs
			}
			return addrs
		}, logger)
		if done, err := responder.Start(ctx); err != nil {
			logger.Warn("mDNS responder unavailable; use the IP address instead", "error", err)
		} else {
			mdnsURL = lan.BaseURL(s.scheme, responder.Host(), port, "")
			wait = func() {
				select {
				case <-done:
				case <-time.After(time.Second):
				}
			}
		}
	}

	if !cfg.LAN.Announce {
		return wait
	}
	logger.Info("reachable on the local network", "urls", urls, "mdns_url", mdnsURL)
	if isTerminal(os.Stderr) {
		printLANBanner(os.Stderr, urls, mdnsURL, s)
	}
	return wait
}

func printLANBanner(w io.Writer, urls []string, mdnsURL string, s lanServer) {
	var b strings.Builder
	b.WriteString("\nClyp is reachable from other devices on this network:\n")
	for _, url := range urls {
		fmt.Fprintf(&b, "  %s\n", url)
	}
	if mdnsURL != "" {
		fmt.Fprintf(&b, "  %s  (mDNS name; may not resolve on every phone)\n", mdnsURL)
	}
	if len(urls) > 0 {
		if qr, err := lan.EncodeQR(urls[0]); err == nil {
			b.WriteString("\nScan with a phone on the same Wi-Fi:\n\n")
			b.WriteString(qr.Terminal())
		}
	}
	if s.scheme == "http" {
		b.WriteString("\nOn other devices, browsers block the camera, clipboard and file checks over plain HTTP.\n")
		b.WriteString("Set CLYP_TLS_SELF_SIGNED=true (or CLYP_TLS_CERT_FILE and CLYP_TLS_KEY_FILE) to serve HTTPS.\n")
	} else if s.fingerprint != "" {
		b.WriteString("\nSelf-signed certificate: browsers show a warning once per device.\n")
		b.WriteString("On iOS Safari, reload the page once after accepting the certificate if live connections fail, or pass a trusted cert via CLYP_TLS_CERT_FILE.\n")
		fmt.Fprintf(&b, "SHA-256 fingerprint: %s\n", s.fingerprint)
	}
	b.WriteString("\n")
	_, _ = io.WriteString(w, b.String())
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
