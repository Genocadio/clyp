import assert from 'node:assert/strict'
import QRCode from 'qrcode'
import { countCandidates, decodeSignal, encodeSignal, isSignalText, minimizeSdp, sdpFingerprint } from './offline-signal'

// A typical Chrome data-channel offer with mDNS host candidates.
const SDP = [
  'v=0',
  'o=- 4611731400430051336 2 IN IP4 127.0.0.1',
  's=-',
  't=0 0',
  'a=group:BUNDLE 0',
  'a=extmap-allow-mixed',
  'a=msid-semantic: WMS',
  'm=application 9 UDP/DTLS/SCTP webrtc-datachannel',
  'c=IN IP4 0.0.0.0',
  'a=candidate:1467250027 1 udp 2122260223 5c0b3f6e-2f1a-4c8e-9a1d-7b0e2f6d1c3a.local 54321 typ host generation 0 network-id 1',
  'a=candidate:1467250028 1 udp 2122194687 9d2e4a1b-6c3f-4e7a-8b5d-2f1c0e9a7b6d.local 54322 typ host generation 0 network-id 2',
  'a=candidate:2999745851 1 udp 2122129151 fe80::1c2b:3aff:fe4d:5e6f 54323 typ host generation 0 network-id 3',
  'a=candidate:435653019 1 tcp 1518280447 5c0b3f6e-2f1a-4c8e-9a1d-7b0e2f6d1c3a.local 9 typ host tcptype active generation 0 network-id 1',
  'a=ice-ufrag:Xk3p',
  'a=ice-pwd:9Hq0b3VqfZ1oYk2pVd7cR8sT',
  'a=ice-options:trickle',
  'a=fingerprint:sha-256 6B:8B:F0:65:5F:78:E2:51:3B:AC:6F:F3:3F:46:1B:35:DC:B8:5F:64:1A:24:C2:43:F0:A1:58:D0:A1:2C:19:08',
  'a=setup:actpass',
  'a=mid:0',
  'a=sctp-port:5000',
  'a=max-message-size:262144',
  '',
].join('\r\n')

async function main() {
  const minimized = minimizeSdp(SDP)
  assert.ok(!minimized.includes(' tcp '), 'TCP candidates are dropped')
  assert.ok(!minimized.includes('fe80::'), 'raw IPv6 candidates are dropped')
  assert.ok(minimized.includes('typ host generation 0 network-id 2'), 'UDP candidates are kept')

  // Compact form: only the dynamic fields, as QR-alphanumeric base32.
  const offer = await encodeSignal('offer', SDP)
  assert.ok(isSignalText(offer))
  assert.match(offer, /^CLYP1OC\.[A-Z2-7]+$/, 'compact code is all QR alphanumeric')
  const decoded = await decodeSignal(offer)
  assert.equal(decoded.kind, 'offer')
  const lines = decoded.sdp.split('\r\n')
  for (const expected of [
    'a=ice-ufrag:Xk3p',
    'a=ice-pwd:9Hq0b3VqfZ1oYk2pVd7cR8sT',
    'a=fingerprint:sha-256 6B:8B:F0:65:5F:78:E2:51:3B:AC:6F:F3:3F:46:1B:35:DC:B8:5F:64:1A:24:C2:43:F0:A1:58:D0:A1:2C:19:08',
    'a=setup:actpass',
    'a=mid:0',
    'a=group:BUNDLE 0',
    'a=sctp-port:5000',
    'a=max-message-size:262144',
    'a=end-of-candidates',
    'm=application 9 UDP/DTLS/SCTP webrtc-datachannel',
  ]) {
    assert.ok(lines.includes(expected), `compact SDP keeps ${expected}`)
  }

  // Firefox-style answer: uppercase UDP, omitted max-message-size, active setup.
  const firefoxAnswerSdp = [
    'v=0',
    'o=mozilla...THIS_IS_SDPARTA-99.0 123456789 0 IN IP4 0.0.0.0',
    's=-',
    't=0 0',
    'a=group:BUNDLE 0',
    'm=application 5000 UDP/DTLS/SCTP webrtc-datachannel',
    'c=IN IP4 192.168.1.42',
    'a=candidate:0 1 UDP 2122252543 192.168.1.42 51123 typ host',
    'a=ice-ufrag:ab12cd34',
    'a=ice-pwd:0123456789abcdef0123456789abcdef',
    'a=fingerprint:sha-256 6B:8B:F0:65:5F:78:E2:51:3B:AC:6F:F3:3F:46:1B:35:DC:B8:5F:64:1A:24:C2:43:F0:A1:58:D0:A1:2C:19:08',
    'a=setup:active',
    'a=mid:0',
    'a=sctp-port:5000',
    '',
  ].join('\r\n')
  const ffEncoded = await encodeSignal('answer', firefoxAnswerSdp)
  assert.match(ffEncoded, /^CLYP1AC\.[A-Z2-7]+$/, 'Firefox answer uses compact form')
  const ffDecoded = await decodeSignal(ffEncoded)
  assert.equal(ffDecoded.kind, 'answer')
  assert.ok(ffDecoded.sdp.includes('a=setup:active'))
  assert.ok(ffDecoded.sdp.includes('a=max-message-size:65536'))
  assert.ok(ffDecoded.sdp.includes('a=end-of-candidates'))
  assert.ok(ffDecoded.sdp.includes(' 192.168.1.42 51123 typ host'))

  // Safari/WebKit-style offer: non-numeric mid ("data"), passive setup, mixed IPv4 + mDNS.
  const safariSdp = [
    'v=0',
    'o=- 987654321 2 IN IP4 127.0.0.1',
    's=-',
    't=0 0',
    'a=group:BUNDLE data',
    'm=application 9 UDP/DTLS/SCTP webrtc-datachannel',
    'c=IN IP4 0.0.0.0',
    'a=candidate:1 1 UDP 2122260223 5c0b3f6e-2f1a-4c8e-9a1d-7b0e2f6d1c3a.local 60123 typ host',
    'a=candidate:2 1 udp 2122194687 10.0.0.8 60124 typ host',
    'a=ice-ufrag:SaF1',
    'a=ice-pwd:SafariWebKitPassword123456',
    'a=fingerprint:sha-256 6B:8B:F0:65:5F:78:E2:51:3B:AC:6F:F3:3F:46:1B:35:DC:B8:5F:64:1A:24:C2:43:F0:A1:58:D0:A1:2C:19:08',
    'a=setup:passive',
    'a=mid:data',
    'a=sctp-port:5000',
    'a=max-message-size:262144',
    '',
  ].join('\r\n')
  const safariDecoded = await decodeSignal(await encodeSignal('answer', safariSdp))
  assert.ok(safariDecoded.sdp.includes('a=group:BUNDLE data'))
  assert.ok(safariDecoded.sdp.includes('a=mid:data'))
  assert.ok(safariDecoded.sdp.includes('a=setup:passive'))
  assert.ok(safariDecoded.sdp.includes(' 10.0.0.8 60124 typ host'))
  const candidates = lines.filter((line) => line.startsWith('a=candidate:'))
  assert.equal(candidates.length, 2, 'UDP IPv4/mDNS host candidates only')
  assert.ok(candidates[0].includes(' 5c0b3f6e-2f1a-4c8e-9a1d-7b0e2f6d1c3a.local 54321 typ host'))
  assert.ok(candidates[1].includes(' 9d2e4a1b-6c3f-4e7a-8b5d-2f1c0e9a7b6d.local 54322 typ host'))
  assert.ok(decoded.sdp.endsWith('\r\n') && decoded.sdp.startsWith('v=0\r\n'))
  assert.equal(sdpFingerprint(decoded.sdp), sdpFingerprint(SDP))
  assert.equal(sdpFingerprint(SDP), '6b8bf0655f78e2513bac6ff33f461b35dcb85f641a24c243f0a158d0a12c1908')
  assert.equal(countCandidates(SDP), 2, 'TCP and raw IPv6 candidates are not counted')
  assert.equal(countCandidates(SDP.replace(/ udp /g, ' tcp ')), 0)
  // Exactly one fingerprint, or none counts: a second (media-level) one would win in the browser.
  const twoFingerprints = SDP.replace('a=setup:actpass', `a=fingerprint:sha-256 ${'AA:'.repeat(31)}AA\r\na=setup:actpass`)
  assert.equal(sdpFingerprint(twoFingerprints), null)
  assert.equal(sdpFingerprint(SDP.replace('a=setup:actpass', 'a=fingerprint:SHA-384 AB:CD\r\na=setup:actpass')), null)
  assert.equal(sdpFingerprint(SDP.replace('sha-256', 'sha-1')), null)
  assert.match(await encodeSignal('offer', twoFingerprints), /^CLYP1OD\./, 'such an SDP never uses the compact form')
  // Lowercase (some scanners) decodes too.
  assert.equal((await decodeSignal(offer.toLowerCase().replace('clyp1oc', 'CLYP1OC'))).sdp.split('\r\n').filter((l) => l.startsWith('a=ice')).join(), lines.filter((l) => l.startsWith('a=ice')).join())

  // IPv4 candidates and an answer role.
  const ipv4 = SDP.replace(/5c0b3f6e-2f1a-4c8e-9a1d-7b0e2f6d1c3a\.local/g, '192.168.1.20').replace('a=setup:actpass', 'a=setup:active')
  const answer = await decodeSignal(await encodeSignal('answer', ipv4))
  assert.equal(answer.kind, 'answer')
  assert.ok(answer.sdp.includes(' 192.168.1.20 54321 typ host'))
  assert.ok(answer.sdp.includes('a=setup:active'))

  // How much smaller the QR gets than the old deflated full SDP.
  const deflated = `CLYP1OD.${await deflateForTest(minimized)}`
  const compactVersion = QRCode.create(offer, { errorCorrectionLevel: 'L' }).version
  const deflatedVersion = QRCode.create(deflated, { errorCorrectionLevel: 'L' }).version
  const modules = (version: number) => (17 + 4 * version) ** 2
  assert.ok(modules(compactVersion) <= modules(deflatedVersion) * 0.5, `compact QR v${compactVersion} vs deflated v${deflatedVersion}`)

  // Anything the compact form cannot carry falls back to the deflated full SDP.
  const noCandidates = SDP.split('\r\n').filter((line) => !line.startsWith('a=candidate:')).join('\r\n')
  assert.equal(countCandidates(noCandidates), 0)
  const fallback = await encodeSignal('offer', noCandidates)
  assert.match(fallback, /^CLYP1OD\./)
  assert.equal((await decodeSignal(fallback)).sdp, `${minimizeSdp(noCandidates).split('\n').join('\r\n')}\r\n`)

  // Plain encoding (browsers without CompressionStream) also decodes.
  const plain = `CLYP1OP.${btoa(minimized).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}`
  assert.equal((await decodeSignal(plain)).sdp, `${minimized.split('\n').join('\r\n')}\r\n`)

  // A compact code must not be able to inject SDP lines.
  const evil = await encodeSignal('offer', SDP.replace('a=ice-ufrag:Xk3p', 'a=ice-ufrag:Xk3p\r\na=evil:1'))
  assert.ok(!(await decodeSignal(evil)).sdp.includes('a=evil'))

  console.log(`offline-signal tests passed (compact QR v${compactVersion} ${offer.length} chars, was v${deflatedVersion})`)

  for (const bad of ['', 'hello', 'CLYP1XD.abc', 'CLYP1OD.@@@', 'CLYP1OD.AAAA', 'CLYP1OP.aGVsbG8', 'CLYP1OC.AAAA', 'CLYP1OC.0189', 'CLYP1OC.']) {
    await assert.rejects(decodeSignal(bad), /connection code/, `rejects ${JSON.stringify(bad)}`)
  }
  assert.equal(isSignalText('https://clyp.app/receive/#code=123456'), false)

}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})

async function deflateForTest(text: string): Promise<string> {
  const stream = new Blob([new TextEncoder().encode(text)]).stream().pipeThrough(new CompressionStream('deflate-raw'))
  const bytes = new Uint8Array(await new Response(stream).arrayBuffer())
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}
