// Small incremental SHA-256. Web Crypto can only hash a whole buffer, and a
// whole 10 GiB file does not fit in memory. This hasher takes chunks as they
// arrive, so send and receive verify without a second full read.

const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
])

const INITIAL = new Uint32Array([
  0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
])

function rotateRight(value: number, bits: number): number {
  return (value >>> bits) | (value << (32 - bits))
}

export class Sha256 {
  private state = new Uint32Array(INITIAL)
  private block = new Uint8Array(64)
  private blockLength = 0
  private totalBytes = 0
  private words = new Uint32Array(64)
  private result: Uint8Array | null = null

  update(data: Uint8Array): this {
    if (this.result) throw new Error('Sha256 is already finalized.')
    this.totalBytes += data.byteLength
    let offset = 0
    if (this.blockLength > 0) {
      const take = Math.min(64 - this.blockLength, data.byteLength)
      this.block.set(data.subarray(0, take), this.blockLength)
      this.blockLength += take
      offset = take
      if (this.blockLength === 64) {
        this.compress(this.block, 0)
        this.blockLength = 0
      }
    }
    while (data.byteLength - offset >= 64) {
      this.compress(data, offset)
      offset += 64
    }
    if (offset < data.byteLength) {
      this.block.set(data.subarray(offset), 0)
      this.blockLength = data.byteLength - offset
    }
    return this
  }

  digest(): Uint8Array {
    if (this.result) return this.result
    const padded = new Uint8Array(this.blockLength < 56 ? 64 : 128)
    padded.set(this.block.subarray(0, this.blockLength))
    padded[this.blockLength] = 0x80
    const view = new DataView(padded.buffer)
    // Bit length as a 64-bit big-endian number. High word covers sizes over 512 MiB.
    view.setUint32(padded.length - 8, Math.floor(this.totalBytes / 0x20000000) >>> 0)
    view.setUint32(padded.length - 4, (this.totalBytes * 8) >>> 0)
    for (let offset = 0; offset < padded.length; offset += 64) this.compress(padded, offset)
    const output = new Uint8Array(32)
    const outputView = new DataView(output.buffer)
    for (let index = 0; index < 8; index++) outputView.setUint32(index * 4, this.state[index])
    this.result = output
    return output
  }

  hex(): string {
    let text = ''
    for (const byte of this.digest()) text += byte.toString(16).padStart(2, '0')
    return text
  }

  private compress(data: Uint8Array, offset: number): void {
    const w = this.words
    for (let index = 0; index < 16; index++) {
      const start = offset + index * 4
      w[index] = (data[start] << 24) | (data[start + 1] << 16) | (data[start + 2] << 8) | data[start + 3]
    }
    for (let index = 16; index < 64; index++) {
      const previous = w[index - 15]
      const recent = w[index - 2]
      const small0 = rotateRight(previous, 7) ^ rotateRight(previous, 18) ^ (previous >>> 3)
      const small1 = rotateRight(recent, 17) ^ rotateRight(recent, 19) ^ (recent >>> 10)
      w[index] = (w[index - 16] + small0 + w[index - 7] + small1) >>> 0
    }

    let a = this.state[0]
    let b = this.state[1]
    let c = this.state[2]
    let d = this.state[3]
    let e = this.state[4]
    let f = this.state[5]
    let g = this.state[6]
    let h = this.state[7]

    for (let index = 0; index < 64; index++) {
      const big1 = rotateRight(e, 6) ^ rotateRight(e, 11) ^ rotateRight(e, 25)
      const choose = (e & f) ^ (~e & g)
      const first = (h + big1 + choose + K[index] + w[index]) >>> 0
      const big0 = rotateRight(a, 2) ^ rotateRight(a, 13) ^ rotateRight(a, 22)
      const majority = (a & b) ^ (a & c) ^ (b & c)
      const second = (big0 + majority) >>> 0
      h = g
      g = f
      f = e
      e = (d + first) >>> 0
      d = c
      c = b
      b = a
      a = (first + second) >>> 0
    }

    this.state[0] = (this.state[0] + a) >>> 0
    this.state[1] = (this.state[1] + b) >>> 0
    this.state[2] = (this.state[2] + c) >>> 0
    this.state[3] = (this.state[3] + d) >>> 0
    this.state[4] = (this.state[4] + e) >>> 0
    this.state[5] = (this.state[5] + f) >>> 0
    this.state[6] = (this.state[6] + g) >>> 0
    this.state[7] = (this.state[7] + h) >>> 0
  }
}

const HASH_SLICE_BYTES = 8 * 1024 * 1024

/** Hashes a file in slices so large uploads do not need one big buffer. */
export async function sha256File(file: Blob): Promise<string> {
  const hasher = new Sha256()
  for (let offset = 0; offset < file.size; offset += HASH_SLICE_BYTES) {
    const end = Math.min(offset + HASH_SLICE_BYTES, file.size)
    hasher.update(new Uint8Array(await file.slice(offset, end).arrayBuffer()))
  }
  return hasher.hex()
}
