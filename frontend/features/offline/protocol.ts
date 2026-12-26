/**
 * Control messages of the offline transfer, sent as JSON text on the data
 * channel; file bytes follow a "start" as binary messages, and "end" carries
 * the SHA-256 both sides computed while streaming. Everything from the
 * other device is untrusted, so each message is checked field by field.
 */
export type ControlMessage =
  | { t: 'start'; id: string; name: string; size: number; type: string }
  | { t: 'end'; id: string; sha256: string }
  | { t: 'abort'; id: string }
  | { t: 'result'; id: string; ok: boolean }

const ID_PATTERN = /^[A-Za-z0-9-]{1,64}$/
const SHA256_PATTERN = /^[0-9a-f]{64}$/
const MAX_MESSAGE_CHARS = 4096

/**
 * Removes control characters and bidirectional overrides, which could make
 * "invoice\u202Egpj.exe" display as "invoiceexe.jpg", and path separators.
 */
export function cleanFileName(raw: string): string {
  const cleaned = raw
    // eslint-disable-next-line no-control-regex
    .replace(/[\u0000-\u001f\u007f-\u009f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, '')
    .replace(/[\\/]/g, '_')
    .trim()
    .slice(0, 255)
  return cleaned === '' || cleaned === '.' || cleaned === '..' ? 'file' : cleaned
}

export function parseControlMessage(raw: string): ControlMessage | null {
  if (raw.length > MAX_MESSAGE_CHARS) return null
  let value: unknown
  try {
    value = JSON.parse(raw)
  } catch {
    return null
  }
  if (typeof value !== 'object' || value === null) return null
  const record = value as Record<string, unknown>
  if (typeof record.id !== 'string' || !ID_PATTERN.test(record.id)) return null
  const id = record.id
  switch (record.t) {
    case 'start':
      if (typeof record.name !== 'string' || typeof record.type !== 'string') return null
      if (typeof record.size !== 'number' || !Number.isSafeInteger(record.size) || record.size < 0) return null
      return { t: 'start', id, name: cleanFileName(record.name), size: record.size, type: record.type.slice(0, 255) }
    case 'end':
      // Every file is verified: an end without a valid hash is refused.
      if (typeof record.sha256 !== 'string' || !SHA256_PATTERN.test(record.sha256)) return null
      return { t: 'end', id, sha256: record.sha256 }
    case 'abort':
      return { t: 'abort', id }
    case 'result':
      return typeof record.ok === 'boolean' ? { t: 'result', id, ok: record.ok } : null
    default:
      return null
  }
}
