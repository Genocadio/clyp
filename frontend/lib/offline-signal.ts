/**
 * Packs a WebRTC offer or answer into short text for a QR code, so two
 * browsers on the same network can connect with no server: one shows its
 * offer, the other scans it and shows an answer, the first scans that.
 *
 * Format: "CLYP1" + kind (O offer, A answer) + encoding + "." + payload.
 * - C (compact, preferred): only what differs between connections (ICE
 *   credentials, DTLS fingerprint, UDP host candidates) in a small binary
 *   form, as uppercase base32. The whole code is then QR alphanumeric (5.5 bits
 *   a character instead of 8), so it is roughly a third of the deflated SDP.
 * - D (deflate) / P (plain): the full SDP as base64url, for descriptions the
 *   compact form cannot hold.
 */
export type SignalKind = 'offer' | 'answer'

const PREFIX = 'CLYP1'
const MAX_SIGNAL_CHARS = 4000
const MAX_SDP_BYTES = 16 * 1024

export class OfflineSignalError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'OfflineSignalError'
  }
}

/** Drops parts of an SDP that cannot help on a LAN, to keep the QR code small. */
export function minimizeSdp(sdp: string): string {
  return sdp
    .split(/\r?\n/)
    .filter((line) => line !== '')
    // TCP candidates are never chosen for a data channel when UDP works on the LAN.
    .filter((line) => !(line.startsWith('a=candidate:') && / tcp /i.test(line)))
    // Raw IPv6 candidates (shown when mDNS candidates are off) make the code too
    // large to scan; IPv4 or .local candidates connect devices on one network.
    .filter((line) => !(line.startsWith('a=candidate:') && /^a=candidate:\S+ \d+ \S+ \d+ [0-9a-f]*:[0-9a-f:]+ /i.test(line)))
    .join('\n')
}

function restoreSdp(text: string): string {
  return `${text.split('\n').join('\r\n')}\r\n`
}

function toBase64Url(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i])
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

function fromBase64Url(text: string): Uint8Array {
  if (!/^[A-Za-z0-9_-]*$/.test(text)) throw new OfflineSignalError('This is not a Clyp connection code.')
  const padded = text.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((text.length + 3) % 4)
  const binary = atob(padded)
  const out = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i)
  return out
}

async function transform(bytes: Uint8Array, stream: CompressionStream | DecompressionStream): Promise<Uint8Array> {
  const output = new Blob([bytes as BlobPart]).stream().pipeThrough(stream)
  return new Uint8Array(await new Response(output).arrayBuffer())
}

// ---------- compact form ----------

const BASE32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
const SETUP_ROLES = ['actpass', 'active', 'passive'] as const
const CAND_IPV4 = 0
const CAND_MDNS = 1 // <uuid>.local, the usual host candidate in browsers
const CAND_NAME = 2
const MAX_COMPACT_CANDIDATES = 8

function toBase32(bytes: Uint8Array): string {
  let out = ''
  let buffer = 0
  let bits = 0
  for (const byte of bytes) {
    buffer = (buffer << 8) | byte
    bits += 8
    while (bits >= 5) {
      out += BASE32[(buffer >>> (bits - 5)) & 31]
      bits -= 5
    }
    buffer &= 0xff
  }
  if (bits > 0) out += BASE32[(buffer << (5 - bits)) & 31]
  return out
}

function fromBase32(text: string): Uint8Array {
  const out: number[] = []
  let buffer = 0
  let bits = 0
  for (const char of text) {
    const value = BASE32.indexOf(char)
    if (value < 0) throw new OfflineSignalError('This is not a Clyp connection code.')
    buffer = ((buffer << 5) | value) & 0xfff
    bits += 5
    if (bits >= 8) {
      out.push((buffer >>> (bits - 8)) & 0xff)
      bits -= 8
    }
  }
  return new Uint8Array(out)
}

interface CompactCandidate {
  address: string
  port: number
}

interface CompactDescription {
  setup: (typeof SETUP_ROLES)[number]
  mid: string
  ufrag: string
  pwd: string
  fingerprint: Uint8Array // SHA-256, 32 bytes
  sctpPort: number
  maxMessageSize: number
  candidates: CompactCandidate[]
}

function sdpAttribute(lines: string[], name: string): string | null {
  const prefix = `a=${name}:`
  const line = lines.find((item) => item.startsWith(prefix))
  return line === undefined ? null : line.slice(prefix.length).trim()
}

/** Returns null when the SDP has anything the compact form cannot carry. */
function parseCompact(sdp: string): CompactDescription | null {
  const lines = sdp.split(/\r?\n/).filter((line) => line !== '')
  if (lines.filter((line) => line.startsWith('m=')).length !== 1) return null
  if (!lines.some((line) => line.startsWith('m=application ') && line.endsWith('webrtc-datachannel'))) return null
  const setup = sdpAttribute(lines, 'setup')?.toLowerCase() ?? null
  const mid = sdpAttribute(lines, 'mid') ?? ''
  const ufrag = sdpAttribute(lines, 'ice-ufrag')
  const pwd = sdpAttribute(lines, 'ice-pwd')
  const fingerprint = sdpFingerprint(sdp)
  const sctpPort = Number(sdpAttribute(lines, 'sctp-port') ?? '5000')
  const maxMessageSize = Number(sdpAttribute(lines, 'max-message-size') ?? '65536')
  if (!setup || !(SETUP_ROLES as readonly string[]).includes(setup) || !ufrag || !pwd || !fingerprint) return null
  if (!/^[\x21-\x7e]{0,32}$/.test(mid) || !/^[A-Za-z0-9+/]{4,255}$/.test(ufrag) || !/^[A-Za-z0-9+/]{22,255}$/.test(pwd)) return null
  if (!Number.isInteger(sctpPort) || sctpPort < 0 || sctpPort > 0xffff) return null
  if (!Number.isInteger(maxMessageSize) || maxMessageSize < 0 || maxMessageSize > 0xffffffff) return null
  const candidates: CompactCandidate[] = []
  for (const line of lines) {
    if (!line.startsWith('a=candidate:')) continue
    // a=candidate:<foundation> <component> <transport> <priority> <address> <port> typ <type> ...
    const parts = line.slice('a=candidate:'.length).split(' ')
    if (parts.length < 8 || parts[1] !== '1' || parts[2].toLowerCase() !== 'udp' || parts[6].toLowerCase() !== 'typ') continue
    const port = Number(parts[5])
    const address = parts[4]
    // Offline pairing has no STUN/TURN: only host candidates. Raw IPv6 ones only bloat the code.
    if (parts[7].toLowerCase() !== 'host' || address.includes(':') || !Number.isInteger(port) || port <= 0 || port > 0xffff) continue
    if (!/^[A-Za-z0-9.-]{1,255}$/.test(address) || candidates.some((c) => c.address === address && c.port === port)) continue
    candidates.push({ address, port })
    if (candidates.length === MAX_COMPACT_CANDIDATES) break
  }
  if (candidates.length === 0) return null
  return {
    setup: setup as CompactDescription['setup'],
    mid,
    ufrag,
    pwd,
    fingerprint: Uint8Array.from({ length: 32 }, (_, i) => parseInt(fingerprint.slice(i * 2, i * 2 + 2), 16)),
    sctpPort,
    maxMessageSize,
    candidates,
  }
}

const MDNS_PATTERN = /^([0-9a-f]{8})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{12})\.local$/
const IPV4_PATTERN = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/

function packCompact(desc: CompactDescription): Uint8Array {
  const out: number[] = []
  const text = (value: string) => {
    const bytes = new TextEncoder().encode(value)
    out.push(bytes.length, ...bytes)
  }
  const u16 = (value: number) => out.push(value >>> 8, value & 0xff)
  out.push(SETUP_ROLES.indexOf(desc.setup))
  text(desc.mid)
  text(desc.ufrag)
  text(desc.pwd)
  out.push(...desc.fingerprint)
  u16(desc.sctpPort)
  out.push(desc.maxMessageSize >>> 24, (desc.maxMessageSize >>> 16) & 0xff, (desc.maxMessageSize >>> 8) & 0xff, desc.maxMessageSize & 0xff)
  out.push(desc.candidates.length)
  for (const { address, port } of desc.candidates) {
    const mdns = MDNS_PATTERN.exec(address)
    const ipv4 = IPV4_PATTERN.exec(address)
    if (mdns) {
      out.push(CAND_MDNS)
      const hex = mdns.slice(1).join('')
      for (let i = 0; i < 32; i += 2) out.push(parseInt(hex.slice(i, i + 2), 16))
    } else if (ipv4 && ipv4.slice(1).every((part) => Number(part) <= 255)) {
      out.push(CAND_IPV4, ...ipv4.slice(1).map(Number))
    } else {
      out.push(CAND_NAME)
      text(address)
    }
    u16(port)
  }
  return new Uint8Array(out)
}

function unpackCompact(bytes: Uint8Array): CompactDescription {
  let at = 0
  const damaged = () => new OfflineSignalError('This connection code is damaged. Scan it again.')
  const take = (count: number) => {
    if (at + count > bytes.length) throw damaged()
    const slice = bytes.subarray(at, at + count)
    at += count
    return slice
  }
  const byte = () => take(1)[0]
  const u16 = () => {
    const [hi, lo] = take(2)
    return (hi << 8) | lo
  }
  const text = (pattern: RegExp) => {
    const value = new TextDecoder('utf-8', { fatal: true }).decode(take(byte()))
    if (!pattern.test(value)) throw damaged()
    return value
  }
  const setup = SETUP_ROLES[byte()]
  if (!setup) throw damaged()
  // Characters allowed by the SDP grammar for these fields: nothing that could add a line.
  const mid = text(/^[\x21-\x7e]*$/)
  const ufrag = text(/^[A-Za-z0-9+/]{4,255}$/)
  const pwd = text(/^[A-Za-z0-9+/]{22,255}$/)
  const fingerprint = take(32).slice()
  const sctpPort = u16()
  const size = take(4)
  const maxMessageSize = ((size[0] << 24) >>> 0) + (size[1] << 16) + (size[2] << 8) + size[3]
  const count = byte()
  if (count === 0 || count > MAX_COMPACT_CANDIDATES) throw damaged()
  const candidates: CompactCandidate[] = []
  for (let i = 0; i < count; i++) {
    const type = byte()
    let address: string
    if (type === CAND_MDNS) {
      const hex = Array.from(take(16), (b) => b.toString(16).padStart(2, '0')).join('')
      address = `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}.local`
    } else if (type === CAND_IPV4) {
      address = Array.from(take(4)).join('.')
    } else if (type === CAND_NAME) {
      address = text(/^[A-Za-z0-9.-]{1,255}$/)
    } else {
      throw damaged()
    }
    const port = u16()
    if (port === 0) throw damaged()
    candidates.push({ address, port })
  }
  if (at !== bytes.length) throw damaged()
  return { setup, mid, ufrag, pwd, fingerprint, sctpPort, maxMessageSize, candidates }
}

function compactToSdp(desc: CompactDescription): string {
  const fingerprint = Array.from(desc.fingerprint, (b) => b.toString(16).toUpperCase().padStart(2, '0')).join(':')
  const midLine = desc.mid === '' ? [] : [`a=mid:${desc.mid}`]
  const bundle = desc.mid === '' ? [] : [`a=group:BUNDLE ${desc.mid}`]
  const lines = [
    'v=0',
    `o=- ${Math.floor(Math.random() * 2 ** 52)} 2 IN IP4 127.0.0.1`,
    's=-',
    't=0 0',
    ...bundle,
    'a=msid-semantic: WMS',
    'm=application 9 UDP/DTLS/SCTP webrtc-datachannel',
    'c=IN IP4 0.0.0.0',
    ...desc.candidates.map(
      // Host type preference 126, earlier candidates preferred, component 1.
      ({ address, port }, index) =>
        `a=candidate:${index + 1} 1 udp ${(126 * 2 ** 24) + ((65535 - index) << 8) + 255} ${address} ${port} typ host generation 0`,
    ),
    // Offline codes carry the full candidate set (no trickle channel), so tell
    // Firefox and Safari immediately that no further candidates will arrive.
    'a=end-of-candidates',
    `a=ice-ufrag:${desc.ufrag}`,
    `a=ice-pwd:${desc.pwd}`,
    `a=fingerprint:sha-256 ${fingerprint}`,
    `a=setup:${desc.setup}`,
    ...midLine,
    `a=sctp-port:${desc.sctpPort}`,
    `a=max-message-size:${desc.maxMessageSize}`,
  ]
  return lines.join('\n')
}

/** True for a candidate line the codes keep: UDP, and not a raw IPv6 address. */
function keptCandidate(line: string): boolean {
  const parts = line.slice('a=candidate:'.length).split(' ')
  return parts.length >= 6 && parts[2]?.toLowerCase() === 'udp' && !parts[4].includes(':')
}

/**
 * Number of ICE candidates a connection code keeps (UDP, IPv4 or .local). A
 * description with none cannot connect, so its code is not worth showing.
 */
export function countCandidates(sdp: string): number {
  return sdp.split(/\r?\n/).filter((line) => line.startsWith('a=candidate:') && keptCandidate(line)).length
}

/**
 * The SHA-256 DTLS fingerprint of an SDP, as lowercase hex without colons, or
 * null unless the SDP has exactly one fingerprint line (any algorithm, any
 * case) and it is SHA-256. Taking "the first" line would let a second,
 * media-level fingerprint (which browsers prefer) slip past every check that
 * binds or displays the fingerprint.
 */
export function sdpFingerprint(sdp: string): string | null {
  const lines = sdp.split(/\r?\n/).filter((line) => /^a=fingerprint:/i.test(line))
  if (lines.length !== 1) return null
  const match = /^a=fingerprint:sha-256 ((?:[0-9A-Fa-f]{2}:){31}[0-9A-Fa-f]{2})\s*$/.exec(lines[0])
  return match ? match[1].replace(/:/g, '').toLowerCase() : null
}

// ---------- full-SDP forms ----------

function canCompress(): boolean {
  return typeof CompressionStream === 'function' && typeof DecompressionStream === 'function'
}

export async function encodeSignal(kind: SignalKind, sdp: string): Promise<string> {
  const raw = new TextEncoder().encode(minimizeSdp(sdp))
  const kindChar = kind === 'offer' ? 'O' : 'A'
  const compact = parseCompact(sdp)
  if (compact) return `${PREFIX}${kindChar}C.${toBase32(packCompact(compact))}`
  if (canCompress()) {
    const packed = await transform(raw, new CompressionStream('deflate-raw'))
    return `${PREFIX}${kindChar}D.${toBase64Url(packed)}`
  }
  return `${PREFIX}${kindChar}P.${toBase64Url(raw)}`
}

export async function decodeSignal(text: string): Promise<{ kind: SignalKind; sdp: string }> {
  const value = text.trim()
  if (value.length > MAX_SIGNAL_CHARS || !value.startsWith(PREFIX) || value[PREFIX.length + 2] !== '.') {
    throw new OfflineSignalError('This is not a Clyp connection code.')
  }
  const kindChar = value[PREFIX.length]
  const encoding = value[PREFIX.length + 1]
  if ((kindChar !== 'O' && kindChar !== 'A') || (encoding !== 'C' && encoding !== 'D' && encoding !== 'P')) {
    throw new OfflineSignalError('This is not a Clyp connection code.')
  }
  const kind: SignalKind = kindChar === 'O' ? 'offer' : 'answer'
  if (encoding === 'C') {
    const payload = value.slice(PREFIX.length + 3).toUpperCase()
    return { kind, sdp: restoreSdp(compactToSdp(unpackCompact(fromBase32(payload)))) }
  }
  let bytes = fromBase64Url(value.slice(PREFIX.length + 3))
  if (encoding === 'D') {
    if (!canCompress()) throw new OfflineSignalError('This browser cannot read compressed connection codes.')
    try {
      bytes = await transform(bytes, new DecompressionStream('deflate-raw'))
    } catch {
      throw new OfflineSignalError('This connection code is damaged. Scan it again.')
    }
  }
  if (bytes.length > MAX_SDP_BYTES) throw new OfflineSignalError('This connection code is too large.')
  const sdp = new TextDecoder().decode(bytes)
  if (!sdp.startsWith('v=0')) throw new OfflineSignalError('This connection code is damaged. Scan it again.')
  return { kind, sdp: restoreSdp(sdp) }
}

/** True for text that looks like a Clyp connection code (for the QR scanner). */
export function isSignalText(text: string): boolean {
  return /^CLYP1[OA][CDP]\./i.test(text.trim())
}
