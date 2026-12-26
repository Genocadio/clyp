import assert from 'node:assert/strict'
import { sweepStaleDirectoryEntries, type OpfsSweepableEntry } from './opfs-stream'

async function main() {
  const now = 1_700_000_000_000
  const maxAgeMs = 24 * 60 * 60 * 1000
  const store = new Map<string, OpfsSweepableEntry>([
    ['old.bin', { kind: 'file', getFile: async () => ({ lastModified: now - maxAgeMs - 1000 }) }],
    ['fresh.bin', { kind: 'file', getFile: async () => ({ lastModified: now - 60_000 }) }],
    ['broken.bin', { kind: 'file', getFile: async () => { throw new Error('unreadable') } }],
    ['subdir', { kind: 'directory' }],
  ])

  const removed = await sweepStaleDirectoryEntries(
    {
      async *entries() {
        for (const entry of store.entries()) yield entry
      },
      async removeEntry(name) {
        store.delete(name)
      },
    },
    maxAgeMs,
    now,
  )

  assert.equal(removed, 2)
  assert.equal(store.has('old.bin'), false)
  assert.equal(store.has('broken.bin'), false)
  assert.equal(store.has('fresh.bin'), true)
  assert.equal(store.has('subdir'), true)
  console.log('opfs-stream tests passed')
}

void main()
