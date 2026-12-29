import assert from 'node:assert/strict'
import type { ApiClient } from '@/lib/api/client'
import type { Upload } from '@/lib/api/types'
import { sendRemainingBytes, UPLOAD_CHUNK_BYTES, UPLOAD_PARALLEL_CHUNKS } from './upload-engine'

const MB = 1024 * 1024

/** A fake server: records chunks, reports the contiguous offset, with per-chunk delays. */
function fakeServer(size: number, delayFor: (start: number) => number, failAt?: number) {
  const received = new Map<number, number>()
  let inFlight = 0
  let maxInFlight = 0
  const log: string[] = []
  const contiguous = () => {
    let offset = 0
    while (received.has(offset)) offset = received.get(offset)!
    return offset
  }
  const api = {
    async appendUploadChunk(_id: string, _token: string, start: number, chunk: Blob) {
      inFlight++
      maxInFlight = Math.max(maxInFlight, inFlight)
      log.push(`start ${start / UPLOAD_CHUNK_BYTES}`)
      await new Promise((resolve) => setTimeout(resolve, delayFor(start)))
      inFlight--
      if (start === failAt) throw new Error('network down')
      received.set(start, start + chunk.size)
      log.push(`done ${start / UPLOAD_CHUNK_BYTES}`)
      return { offset: contiguous() }
    },
    async getUpload() {
      return { upload: { id: 'u', offset: contiguous(), size } as Upload }
    },
  } as unknown as ApiClient
  return { api, received, log, maxInFlight: () => maxInFlight, contiguous }
}

async function main() {
  // Every byte goes exactly once; never more than the window in flight.
  {
    const size = 10 * UPLOAD_CHUNK_BYTES + 5 * MB
    const server = fakeServer(size, () => 5)
    const progress: number[] = []
    await sendRemainingBytes({
      api: server.api, token: 't', upload: { id: 'u', offset: 0, size } as Upload,
      file: new Blob([new Uint8Array(size)]), onProgress: (o) => progress.push(o),
    })
    assert.equal(server.contiguous(), size)
    assert.equal(server.received.size, 11)
    assert.ok(server.maxInFlight() <= 6 && server.maxInFlight() >= UPLOAD_PARALLEL_CHUNKS)
    assert.equal(progress.at(-1), size)
    assert.ok(progress.every((value, i) => i === 0 || value >= progress[i - 1]), 'progress never goes back')
  }

  // One slow chunk does not hold the others: later chunks start while it is still going.
  {
    const size = 8 * UPLOAD_CHUNK_BYTES
    const server = fakeServer(size, (start) => (start === 0 ? 120 : 5))
    await sendRemainingBytes({
      api: server.api, token: 't', upload: { id: 'u', offset: 0, size } as Upload,
      file: new Blob([new Uint8Array(size)]), onProgress: () => undefined,
    })
    const slowDone = server.log.indexOf('done 0')
    const startedBefore = server.log.slice(0, slowDone).filter((line) => line.startsWith('start')).length
    assert.ok(startedBefore > UPLOAD_PARALLEL_CHUNKS, `only ${startedBefore} chunks started while chunk 0 was slow`)
  }

  // Resumes from the server's offset.
  {
    const size = 4 * UPLOAD_CHUNK_BYTES
    const server = fakeServer(size, () => 1)
    server.received.set(0, UPLOAD_CHUNK_BYTES)
    await sendRemainingBytes({
      api: server.api, token: 't', upload: { id: 'u', offset: UPLOAD_CHUNK_BYTES, size } as Upload,
      file: new Blob([new Uint8Array(size)]), onProgress: () => undefined,
    })
    assert.ok(!server.log.includes('start 0'), 'the confirmed chunk is not re-sent')
    assert.equal(server.contiguous(), size)
  }

  // A failing chunk fails the upload after the others settle.
  {
    const size = 6 * UPLOAD_CHUNK_BYTES
    const server = fakeServer(size, () => 2, 2 * UPLOAD_CHUNK_BYTES)
    await assert.rejects(
      sendRemainingBytes({
        api: server.api, token: 't', upload: { id: 'u', offset: 0, size } as Upload,
        file: new Blob([new Uint8Array(size)]), onProgress: () => undefined,
      }),
      /network down/,
    )
  }

  // Empty and already-complete uploads finish without sending.
  {
    const server = fakeServer(10, () => 1)
    server.received.set(0, 10)
    await sendRemainingBytes({
      api: server.api, token: 't', upload: { id: 'u', offset: 10, size: 10 } as Upload,
      file: new Blob([new Uint8Array(10)]), onProgress: () => undefined,
    })
    assert.equal(server.log.length, 0)
  }

  console.log('upload-engine tests passed')
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
