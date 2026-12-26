# Real-Device Verification Checklist

Automated Go tests, Bun unit tests, and TypeScript builds verify protocol math and state machines, but real browsers, mobile OS power management, NATs, and TLS stacks must be checked on physical devices before tagging a release.

## 1. QR Camera Scanner (iOS Safari + Firefox + Android Chrome)
- [ ] Start Clyp serving the static web bundle (`CLYP_WEB_DIR=../frontend/out go run ./cmd/clyp` over HTTPS).
- [ ] Open `/receive` on **iOS Safari**, **Desktop/Android Firefox**, and **Android Chrome**.
- [ ] Verify the **"Scan QR"** button appears and camera preview opens (confirms `Permissions-Policy: camera=(self)` and lazy `jsqr` fallback where `BarcodeDetector` is absent).
- [ ] Scan an encrypted Link Share QR (`#k=...`) and verify `#k=` is extracted and stripped from the URL bar.

## 2. Offline Compact QR Pairing (`/offline`) Across 3 Engines
- [ ] Test **Chrome ↔ Safari (iOS)** and **Chrome ↔ Firefox** on the same Wi-Fi (or phone hotspot with mobile data off).
- [ ] Host creates Offer QR → Guest scans Offer QR and displays Answer QR → Host scans Answer QR.
- [ ] Confirm DataChannel opens, 7-emoji SAS matches identically on both screens, and a > 50 MB file transfers and verifies SHA-256 without errors.

## 3. Live-Room E2EE Relay Behind Nginx HTTP/2
- [ ] Deploy behind `deploy/nginx/clyp.app.conf` or `deploy/nginx/server.nexxserve.dev.conf` (`http2`, `proxy_request_buffering off`, `proxy_buffering off`).
- [ ] Force relay path (e.g. cellular vs. corporate/strict NAT or temporary WebRTC block) between two devices.
- [ ] Confirm `key_commit` → `key` exchange succeeds, 7-emoji SAS matches, and transfer shows **End-to-end encrypted**.
- [ ] Send a > 100 MB file from **Chrome** (tests `fetch(..., { duplex: 'half' })` HTTP/2 streaming) and from **Safari/Firefox** (tests HTTP/1.1/XHR fallback).
- [ ] Toggle airplane mode for 5 seconds mid-transfer and confirm frame-aligned resume completes without re-sending from 0.

## 4. Local LAN Mode, mDNS & iOS Self-Signed `wss://`
- [ ] Run `CLYP_MODE=local CLYP_TLS_AUTO=true ./clyp` on macOS, Linux (with Avahi), or Windows.
- [ ] Verify `https://clyp.local:<port>` resolves from macOS, Windows, Linux, and Android on the same LAN (check `AAAA` NSEC negative caching does not stall Chrome).
- [ ] On **iOS Safari**, accept the self-signed certificate warning, open a Live Room, and verify whether `wss://` connects (or that the reload/trust guidance banner appears clearly if WebKit blocks the WebSocket).

## 5. Streaming Zero-Knowledge E2EE Link Shares (Browser ↔ Browser & CLI ↔ Browser)
- [ ] In the browser, create a Link Share with **Encrypt link end-to-end** enabled and upload a > 250 MB file from a phone or laptop.
- [ ] Confirm upload starts immediately (chunk-by-chunk encryption) and memory stays flat.
- [ ] Open the `#k=` share link on a second device (including a phone): verify single-file download decrypts via OPFS, restores the original filename, and **Download all (ZIP)** bundles decrypted files with original filenames.
- [ ] Open the same share link **without** `#k=`: verify decryption fails cleanly with the missing-key message and the download lease is released.
- [ ] Cross-test CLI ↔ Browser:
  - `clyp send --server https://<host> ./test.bin` → open printed `#code=...&k=...` URL in browser → verify code pre-fills and file decrypts.
  - Create E2EE Link Share in browser → run `clyp get "https://<host>/s/shr_...#code=...&k=..."` → verify exact file hash matches.

## 6. Mobile Screen Wake Lock & Security Headers
- [ ] Start a multi-minute upload or Live Room transfer on Android Chrome and iOS Safari; verify the screen stays awake while active and resumes normal sleep timeout once finished or cancelled.
- [ ] Inspect response headers on production HTTPS (`curl -sI https://<host>/`):
  - `Permissions-Policy: camera=(self), microphone=(), geolocation=()`
  - `Content-Security-Policy` present (and zero CSP violation errors in browser DevTools console across `/`, `/create`, `/receive`, `/offline`, `/privacy`)
  - `Strict-Transport-Security: max-age=31536000; includeSubDomains`
