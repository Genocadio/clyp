/**
 * Short authentication strings: both devices show the same 7 emoji only when
 * they hold the same pair of keys. If someone between them (a rewritten QR
 * code, a compromised server) swapped a key, the emoji differ, and the people
 * holding the devices can see it.
 *
 * Emoji table from the Matrix spec (SAS method "emoji"): 64 symbols chosen to
 * be easy to tell apart and to name aloud.
 */
export const SAS_EMOJI: ReadonlyArray<readonly [emoji: string, name: string]> = [
  ['🐶', 'Dog'], ['🐱', 'Cat'], ['🦁', 'Lion'], ['🐎', 'Horse'], ['🦄', 'Unicorn'], ['🐷', 'Pig'], ['🐘', 'Elephant'], ['🐰', 'Rabbit'],
  ['🐼', 'Panda'], ['🐓', 'Rooster'], ['🐧', 'Penguin'], ['🐢', 'Turtle'], ['🐟', 'Fish'], ['🐙', 'Octopus'], ['🦋', 'Butterfly'], ['🌷', 'Flower'],
  ['🌳', 'Tree'], ['🌵', 'Cactus'], ['🍄', 'Mushroom'], ['🌏', 'Globe'], ['🌙', 'Moon'], ['☁️', 'Cloud'], ['🔥', 'Fire'], ['🍌', 'Banana'],
  ['🍎', 'Apple'], ['🍓', 'Strawberry'], ['🌽', 'Corn'], ['🍕', 'Pizza'], ['🎂', 'Cake'], ['❤️', 'Heart'], ['😀', 'Smiley'], ['🤖', 'Robot'],
  ['🎩', 'Hat'], ['👓', 'Glasses'], ['🔧', 'Spanner'], ['🎅', 'Santa'], ['👍', 'Thumbs up'], ['☂️', 'Umbrella'], ['⌛', 'Hourglass'], ['⏰', 'Clock'],
  ['🎁', 'Gift'], ['💡', 'Light bulb'], ['📕', 'Book'], ['✏️', 'Pencil'], ['📎', 'Paperclip'], ['✂️', 'Scissors'], ['🔒', 'Lock'], ['🔑', 'Key'],
  ['🔨', 'Hammer'], ['☎️', 'Telephone'], ['🏁', 'Flag'], ['🚂', 'Train'], ['🚲', 'Bicycle'], ['✈️', 'Plane'], ['🚀', 'Rocket'], ['🏆', 'Trophy'],
  ['⚽', 'Ball'], ['🎸', 'Guitar'], ['🎺', 'Trumpet'], ['🔔', 'Bell'], ['⚓', 'Anchor'], ['🎧', 'Headphones'], ['📁', 'Folder'], ['📌', 'Pin'],
]

/**
 * 7 emoji × 6 bits = 42 bits, the same length as Matrix. Unlike Matrix, keys
 * are not committed before they are revealed, so a server that relays both
 * keys could search ~2^42 key pairs for one matching both sides' emoji. That
 * is far beyond a live session for a casual attacker, but it is the limit of
 * this check; a hash commitment in the key exchange would remove it.
 */
export const SAS_LENGTH = 7

export interface SasSymbol {
  emoji: string
  name: string
}

function compareBytes(a: Uint8Array, b: Uint8Array): number {
  const length = Math.min(a.length, b.length)
  for (let i = 0; i < length; i++) {
    if (a[i] !== b[i]) return a[i] - b[i]
  }
  return a.length - b.length
}

/**
 * Derives the emoji from two public values (DTLS fingerprints or ECDH public
 * keys). Order does not matter, so both sides get the same result. `context`
 * separates uses (offline pairing vs. a live room), so one pair never yields
 * the same emoji in two places.
 */
export async function deriveSas(a: Uint8Array, b: Uint8Array, context: string): Promise<SasSymbol[]> {
  if (a.length === 0 || b.length === 0) throw new Error('SAS needs two non-empty keys')
  const [first, second] = compareBytes(a, b) <= 0 ? [a, b] : [b, a]
  // Length-prefixed, so ("ab", "c") and ("a", "bc") differ.
  const input = new Uint8Array(4 + first.length + second.length)
  new DataView(input.buffer).setUint16(0, first.length)
  input.set(first, 2)
  new DataView(input.buffer).setUint16(2 + first.length, second.length)
  input.set(second, 4 + first.length)
  const key = await crypto.subtle.importKey('raw', input, 'HKDF', false, ['deriveBits'])
  const bits = new Uint8Array(
    await crypto.subtle.deriveBits(
      { name: 'HKDF', hash: 'SHA-256', salt: new TextEncoder().encode('clyp-sas-v1'), info: new TextEncoder().encode(context) },
      key,
      48,
    ),
  )
  const symbols: SasSymbol[] = []
  for (let i = 0; i < SAS_LENGTH; i++) {
    const bitOffset = i * 6
    const byte = bitOffset >> 3
    const word = (bits[byte] << 8) | (bits[byte + 1] ?? 0)
    const index = (word >> (10 - (bitOffset & 7))) & 63
    const [emoji, name] = SAS_EMOJI[index]
    symbols.push({ emoji, name })
  }
  return symbols
}

export function hexToBytes(hex: string): Uint8Array {
  if (!/^(?:[0-9a-f]{2})*$/i.test(hex)) throw new Error('invalid hex')
  const out = new Uint8Array(hex.length / 2)
  for (let i = 0; i < out.length; i++) out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16)
  return out
}

/** True when WebCrypto is available (secure contexts: HTTPS or localhost). */
export function canDeriveSas(): boolean {
  return typeof globalThis.crypto?.subtle?.deriveBits === 'function'
}
