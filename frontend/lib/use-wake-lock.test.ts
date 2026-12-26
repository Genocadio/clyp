import assert from 'node:assert/strict'
import { startWakeLock, type WakeLockSentinelLike } from './use-wake-lock'

async function flush() {
  await Promise.resolve()
  await Promise.resolve()
}

async function testAcquireAndRelease() {
  let requests = 0
  let releases = 0
  const stop = startWakeLock({
    request: async () => {
      requests++
      return {
        released: false,
        release: async () => {
          releases++
        },
      }
    },
    getVisibilityState: () => 'visible',
    addVisibilityListener: () => undefined,
    removeVisibilityListener: () => undefined,
  })
  await flush()
  assert.equal(requests, 1)
  assert.equal(releases, 0)
  stop()
  await flush()
  assert.equal(releases, 1)
}

async function testStopBeforeRequestResolvesReleasesImmediately() {
  let resolveLock!: (lock: WakeLockSentinelLike) => void
  let released = false
  const stop = startWakeLock({
    request: () => new Promise<WakeLockSentinelLike>((resolve) => (resolveLock = resolve)),
    getVisibilityState: () => 'visible',
    addVisibilityListener: () => undefined,
    removeVisibilityListener: () => undefined,
  })
  stop()
  resolveLock({
    release: async () => {
      released = true
    },
  })
  await flush()
  assert.equal(released, true)
}

async function testReacquiresOnVisibilityVisible() {
  let requests = 0
  let releases = 0
  let state: DocumentVisibilityState = 'visible'
  const listeners: Array<() => void> = []
  const stop = startWakeLock({
    request: async () => {
      requests++
      return {
        released: false,
        release: async () => {
          releases++
        },
      }
    },
    getVisibilityState: () => state,
    addVisibilityListener: (fn) => {
      listeners.push(fn)
    },
    removeVisibilityListener: (fn) => {
      const idx = listeners.indexOf(fn)
      if (idx >= 0) listeners.splice(idx, 1)
    },
  })
  await flush()
  assert.equal(requests, 1)

  state = 'hidden'
  for (const fn of listeners) fn()
  await flush()
  assert.equal(releases, 1)

  state = 'visible'
  for (const fn of listeners) fn()
  await flush()
  assert.equal(requests, 2)

  stop()
  assert.equal(listeners.length, 0)
}

async function main() {
  await testAcquireAndRelease()
  await testStopBeforeRequestResolvesReleasesImmediately()
  await testReacquiresOnVisibilityVisible()
  console.log('use-wake-lock.test.ts: all passed')
}

void main()
