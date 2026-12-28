import assert from 'node:assert/strict'
import {
  derivePeerSession,
  E2EE_FRAME_BYTES,
  FrameOpener,
  generateRoomKeyPair,
  transferKey,
} from '@/lib/room-e2ee'
import { uploadSealedRelay } from './e2ee-relay'

async function readStream(body: unknown): Promise<Uint8Array> {
  if (body instanceof ReadableStream) {
    const reader = body.getReader()
    const chunks: Uint8Array[] = []
    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      chunks.push(value as Uint8Array)
    }
    const total = chunks.reduce((sum, c) => sum + c.length, 0)
    const out = new Uint8Array(total)
    let at = 0
    for (const c of chunks) {
      out.set(c, at)
      at += c.length
    }
    return out
  }
  if (body instanceof Blob) return new Uint8Array(await body.arrayBuffer())
  throw new Error('unexpected body type')
}

async function openAll(opener: FrameOpener, cipher: Uint8Array): Promise<Uint8Array> {
  const parts = await opener.push(cipher)
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
  let at = 0
  for (const part of parts) {
    out.set(part, at)
    at += part.length
  }
  return out
}

async function main() {
  const alice = await generateRoomKeyPair()
  const bob = await generateRoomKeyPair()
  const sessionA = await derivePeerSession(alice, bob.publicKey, 'rom_relay_test')
  const sessionB = await derivePeerSession(bob, alice.publicKey, 'rom_relay_test')
  const sendKey = await transferKey(sessionA, 'tr_1', true)
  const recvKey = await transferKey(sessionB, 'tr_1', false)

  // 2.5 frames (160 KiB) so we exercise multi-frame streaming and mid-file resume at frame 2.
  const plain = new Uint8Array(E2EE_FRAME_BYTES * 2 + 32_768)
  for (let i = 0; i < plain.length; i++) plain[i] = (i * 131 + 17) & 0xff
  const file = new Blob([plain])

  const originalFetch = globalThis.fetch
  const originalXhr = globalThis.XMLHttpRequest
  const originalRequest = globalThis.Request

  // Simulate Chromium's Request constructor accessing the `duplex` getter on ReadableStream bodies.
  class StreamingCapableRequest {
    headers = new Headers()
    constructor(_url: string, init?: { duplex?: string }) {
      void init?.duplex
    }
  }
  globalThis.Request = StreamingCapableRequest as unknown as typeof Request

  try {
    // 1) Streaming fetch upload (HTTP/2 duplex: 'half') + mid-file frame-aligned resume.
    let capturedCipher: Uint8Array = new Uint8Array(0)
    let sawDuplexHalf = false
    globalThis.fetch = (async (_input: unknown, init?: RequestInit & { duplex?: string }) => {
      sawDuplexHalf = init?.duplex === 'half'
      capturedCipher = await readStream(init?.body)
      return new Response(null, { status: 204 })
    }) as typeof fetch

    let lastProgress = 0
    const abort = new AbortController()
    await uploadSealedRelay(
      'https://example.invalid/relay/tr_1',
      'tok',
      file,
      sendKey,
      0,
      (n) => {
        lastProgress = n
      },
      abort.signal,
    )
    assert.equal(sawDuplexHalf, true, 'used duplex: half streaming fetch')
    assert.equal(lastProgress, capturedCipher.length)
    const fullOpener = new FrameOpener(recvKey, plain.length, 0)
    assert.deepEqual(await openAll(fullOpener, capturedCipher), plain)
    assert.equal(fullOpener.complete, true)

    // Mid-file resume starting at frame 2.
    await uploadSealedRelay(
      'https://example.invalid/relay/tr_1',
      'tok',
      file,
      sendKey,
      2,
      () => undefined,
      abort.signal,
    )
    const resumeOpener = new FrameOpener(recvKey, plain.length, 2)
    assert.deepEqual(await openAll(resumeOpener, capturedCipher), plain.subarray(E2EE_FRAME_BYTES * 2))
    assert.equal(resumeOpener.complete, true)

    // 2) HTTP/1.1 streaming failure (TypeError) falls back seamlessly to sealedBody + XHR.
    let xhrBody: Blob | null = null
    globalThis.fetch = (async () => {
      throw new TypeError('ERR_H2_OR_QUIC_REQUIRED')
    }) as typeof fetch
    class FakeXHR {
      status = 204
      upload: { onprogress: ((e: { lengthComputable: boolean; loaded: number }) => void) | null } = { onprogress: null }
      onload: (() => void) | null = null
      onerror: (() => void) | null = null
      onabort: (() => void) | null = null
      open() {}
      setRequestHeader() {}
      abort() {}
      send(body: Blob) {
        xhrBody = body
        this.upload.onprogress?.({ lengthComputable: true, loaded: body.size })
        this.onload?.()
      }
    }
    globalThis.XMLHttpRequest = FakeXHR as unknown as typeof XMLHttpRequest

    await uploadSealedRelay(
      'https://example.invalid/relay/tr_1',
      'tok',
      file,
      sendKey,
      0,
      () => undefined,
      abort.signal,
    )
    assert.ok(xhrBody !== null, 'fell back to XHR sealed body')
    const fallbackBytes = new Uint8Array(await (xhrBody as Blob).arrayBuffer())
    const fallbackOpener = new FrameOpener(recvKey, plain.length, 0)
    assert.deepEqual(await openAll(fallbackOpener, fallbackBytes), plain)
    assert.equal(fallbackOpener.complete, true)

    // 3) Large (> 4 MiB) file on Safari/Firefox/HTTP/1.1 streams in sequential 4 MiB chunk=1 PUT slices.
    const bigPlain = new Uint8Array(E2EE_FRAME_BYTES * 70 + 1024) // ~4.375 MiB -> 2 slices (64 frames + 7 frames)
    for (let i = 0; i < bigPlain.length; i += 97) bigPlain[i] = (i * 31 + 7) & 0xff
    const bigFile = new Blob([bigPlain])
    const sendBigKey = await transferKey(sessionA, 'tr_big', true)
    const recvBigKey = await transferKey(sessionB, 'tr_big', false)

    const chunkCalls: Array<{ url: string; bytes: Uint8Array }> = []
    class ChunkCaptureXHR {
      status = 204
      private targetUrl = ''
      upload: { onprogress: ((e: { lengthComputable: boolean; loaded: number }) => void) | null } = { onprogress: null }
      onload: (() => void) | null = null
      onerror: (() => void) | null = null
      onabort: (() => void) | null = null
      open(_method: string, url: string) {
        this.targetUrl = url
      }
      setRequestHeader() {}
      abort() {}
      send(body: Blob) {
        void body.arrayBuffer().then((buf) => {
          chunkCalls.push({ url: this.targetUrl, bytes: new Uint8Array(buf) })
          this.upload.onprogress?.({ lengthComputable: true, loaded: buf.byteLength })
          this.onload?.()
        })
      }
    }
    globalThis.XMLHttpRequest = ChunkCaptureXHR as unknown as typeof XMLHttpRequest

    await uploadSealedRelay(
      'https://example.invalid/relay/tr_big?offset=0',
      'tok',
      bigFile,
      sendBigKey,
      0,
      () => undefined,
      abort.signal,
    )
    assert.equal(chunkCalls.length, 2, 'large file split into 2 chunked PUT slices')
    assert.equal(new URL(chunkCalls[0].url).searchParams.get('chunk'), '1')
    assert.equal(new URL(chunkCalls[0].url).searchParams.get('final'), '0')
    assert.equal(new URL(chunkCalls[0].url).searchParams.get('chunk_offset'), '0')
    assert.equal(new URL(chunkCalls[1].url).searchParams.get('chunk'), '1')
    assert.equal(new URL(chunkCalls[1].url).searchParams.get('final'), '1')
    assert.equal(new URL(chunkCalls[1].url).searchParams.get('chunk_offset'), String(chunkCalls[0].bytes.byteLength))

    const combined = new Uint8Array(chunkCalls[0].bytes.byteLength + chunkCalls[1].bytes.byteLength)
    combined.set(chunkCalls[0].bytes, 0)
    combined.set(chunkCalls[1].bytes, chunkCalls[0].bytes.byteLength)
    const bigOpener = new FrameOpener(recvBigKey, bigPlain.length, 0)
    assert.deepEqual(await openAll(bigOpener, combined), bigPlain)
    assert.equal(bigOpener.complete, true)

    console.log('e2ee-relay tests passed')
  } finally {
    globalThis.fetch = originalFetch
    globalThis.XMLHttpRequest = originalXhr
    globalThis.Request = originalRequest
  }
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
