/**
 * Minimal ZIP writer (store method, no compression) for bundling downloads in
 * the browser. Files are already compressed formats far more often than not,
 * and storing keeps the build fast and the code small.
 *
 * Limits: no ZIP64, so each file and the whole archive must stay under 4 GiB,
 * and at most 65,535 entries.
 */

export interface ZipEntry {
  name: string
  data: Blob
  modified?: Date
}

export class ZipLimitError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'ZipLimitError'
  }
}

const MAX_ZIP32 = 0xffffffff
const MAX_ENTRIES = 0xffff
const CRC_SLICE_BYTES = 4 * 1024 * 1024
const UTF8_FLAG = 0x0800

let crcTable: Uint32Array | null = null

function getCrcTable(): Uint32Array {
  if (crcTable) return crcTable
  const table = new Uint32Array(256)
  for (let n = 0; n < 256; n++) {
    let c = n
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1
    table[n] = c >>> 0
  }
  crcTable = table
  return table
}

/** Continues a CRC-32 over more bytes. Start with crc = 0. */
export function crc32(bytes: Uint8Array, crc = 0): number {
  const table = getCrcTable()
  let c = ~crc >>> 0
  for (let i = 0; i < bytes.length; i++) c = table[(c ^ bytes[i]) & 0xff] ^ (c >>> 8)
  return ~c >>> 0
}

async function crc32Blob(blob: Blob): Promise<number> {
  let crc = 0
  for (let offset = 0; offset < blob.size; offset += CRC_SLICE_BYTES) {
    const slice = blob.slice(offset, Math.min(offset + CRC_SLICE_BYTES, blob.size))
    crc = crc32(new Uint8Array(await slice.arrayBuffer()), crc)
  }
  return crc
}

function dosDateTime(date: Date): { time: number; date: number } {
  const year = Math.min(Math.max(date.getFullYear(), 1980), 2107)
  return {
    time: (date.getHours() << 11) | (date.getMinutes() << 5) | Math.floor(date.getSeconds() / 2),
    date: ((year - 1980) << 9) | ((date.getMonth() + 1) << 5) | date.getDate(),
  }
}

/** Removes path parts and characters that unzip tools treat as directories or reject. */
export function safeEntryName(name: string): string {
  const base = name.split(/[\\/]/).pop() ?? ''
  // eslint-disable-next-line no-control-regex
  const cleaned = base.replace(/[\u0000-\u001f]/g, '').trim()
  return cleaned === '' || cleaned === '.' || cleaned === '..' ? 'file' : cleaned
}

/** Gives every entry a unique name: "a.txt", "a (2).txt", "a (3).txt". Comparison ignores case. */
export function uniqueEntryNames(names: string[]): string[] {
  const used = new Set<string>()
  return names.map((raw) => {
    const name = safeEntryName(raw)
    let candidate = name
    const dot = name.lastIndexOf('.')
    const stem = dot > 0 ? name.slice(0, dot) : name
    const ext = dot > 0 ? name.slice(dot) : ''
    for (let n = 2; used.has(candidate.toLowerCase()); n++) candidate = `${stem} (${n})${ext}`
    used.add(candidate.toLowerCase())
    return candidate
  })
}

/** Builds a ZIP archive. onProgress reports the bytes of file data processed so far. */
export async function buildZip(entries: ZipEntry[], onProgress?: (processed: number) => void): Promise<Blob> {
  if (entries.length > MAX_ENTRIES) throw new ZipLimitError('Too many files to put in one ZIP.')
  const encoder = new TextEncoder()
  const names = uniqueEntryNames(entries.map((entry) => entry.name))
  const parts: BlobPart[] = []
  const central: Uint8Array[] = []
  let offset = 0
  let processed = 0

  for (const [index, entry] of entries.entries()) {
    const nameBytes = encoder.encode(names[index])
    const size = entry.data.size
    if (size >= MAX_ZIP32 || offset + 30 + nameBytes.length + size >= MAX_ZIP32) {
      throw new ZipLimitError('These files are too large to put in one ZIP (4 GB limit).')
    }
    const crc = await crc32Blob(entry.data)
    const { time, date } = dosDateTime(entry.modified ?? new Date())

    const local = new Uint8Array(30 + nameBytes.length)
    const lv = new DataView(local.buffer)
    lv.setUint32(0, 0x04034b50, true)
    lv.setUint16(4, 20, true) // version needed
    lv.setUint16(6, UTF8_FLAG, true)
    lv.setUint16(8, 0, true) // store
    lv.setUint16(10, time, true)
    lv.setUint16(12, date, true)
    lv.setUint32(14, crc, true)
    lv.setUint32(18, size, true)
    lv.setUint32(22, size, true)
    lv.setUint16(26, nameBytes.length, true)
    lv.setUint16(28, 0, true)
    local.set(nameBytes, 30)

    const header = new Uint8Array(46 + nameBytes.length)
    const cv = new DataView(header.buffer)
    cv.setUint32(0, 0x02014b50, true)
    cv.setUint16(4, 20, true) // version made by
    cv.setUint16(6, 20, true) // version needed
    cv.setUint16(8, UTF8_FLAG, true)
    cv.setUint16(10, 0, true)
    cv.setUint16(12, time, true)
    cv.setUint16(14, date, true)
    cv.setUint32(16, crc, true)
    cv.setUint32(20, size, true)
    cv.setUint32(24, size, true)
    cv.setUint16(28, nameBytes.length, true)
    // extra length, comment length, disk number, internal and external attributes stay 0
    cv.setUint32(42, offset, true)
    header.set(nameBytes, 46)

    parts.push(local, entry.data)
    central.push(header)
    offset += local.length + size
    processed += size
    onProgress?.(processed)
  }

  const centralSize = central.reduce((sum, header) => sum + header.length, 0)
  if (offset + centralSize + 22 >= MAX_ZIP32) {
    throw new ZipLimitError('These files are too large to put in one ZIP (4 GB limit).')
  }
  const end = new Uint8Array(22)
  const ev = new DataView(end.buffer)
  ev.setUint32(0, 0x06054b50, true)
  ev.setUint16(8, entries.length, true)
  ev.setUint16(10, entries.length, true)
  ev.setUint32(12, centralSize, true)
  ev.setUint32(16, offset, true)

  return new Blob([...parts, ...central, end] as BlobPart[], { type: 'application/zip' })
}
