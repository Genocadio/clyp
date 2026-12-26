export const SHARE_ID_PATTERN = /^shr_[a-z2-7]{26}$/
export const MANAGEMENT_KEY_PATTERN = /^clyp_[A-Za-z0-9_-]{43}$/
/** Seven digits (six plus a check digit, see lib/damm.ts), or six for codes issued before. */
export const ACCESS_CODE_PATTERN = /^\d{6,7}$/
export const PIN_PATTERN = /^\d{4,8}$/

export const MAX_FILE_BYTES = 1024 * 1024 * 1024 // 1 GiB per file for link uploads
export const MAX_SHARE_BYTES = 2 * 1024 * 1024 * 1024 // 2 GiB total per link share
export const MAX_DIRECT_FILE_BYTES = 10 * 1024 * 1024 * 1024 // 10 GiB per file over direct WebRTC
export const MAX_DIRECT_FILES = 50
export const MAX_DIRECT_BYTES = 20 * 1024 * 1024 * 1024 // 20 GiB total per live room
export const MAX_IN_MEMORY_DIRECT_BYTES = 64 * 1024 * 1024 // Stream via OPFS above 64 MiB
export const MAX_TEXT_BYTES = 100_000
export const MAX_NAME_LENGTH = 255

export const LIFETIME_OPTIONS = [
  { seconds: 3600, label: '1 hour' },
  { seconds: 7200, label: '2 hours' },
  { seconds: 86_400, label: '1 day' },
] as const

export function validateFileName(name: string): string | null {
  const trimmed = name.trim()
  if (trimmed.length === 0) return 'Enter a name for this item.'
  if (trimmed.length > MAX_NAME_LENGTH) return `Names can be up to ${MAX_NAME_LENGTH} characters.`
  if (/[\\/]/.test(trimmed)) return 'Names cannot contain slashes.'
  return null
}

export function utf8ByteLength(text: string): number {
  return new TextEncoder().encode(text).byteLength
}
