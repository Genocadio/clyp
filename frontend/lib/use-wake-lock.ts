'use client'

import { useEffect } from 'react'

export interface WakeLockSentinelLike {
  released?: boolean
  release(): Promise<void>
}

export interface WakeLockEnv {
  request?: (type: 'screen') => Promise<WakeLockSentinelLike>
  getVisibilityState?: () => DocumentVisibilityState
  addVisibilityListener?: (listener: () => void) => void
  removeVisibilityListener?: (listener: () => void) => void
}

/**
 * Manages a Screen Wake Lock while a transfer is active so mobile screens do
 * not lock and kill WebRTC DataChannels, live-room sockets, or large uploads.
 */
export function startWakeLock(env?: WakeLockEnv): () => void {
  const request =
    env?.request ??
    (typeof navigator !== 'undefined' && typeof navigator.wakeLock?.request === 'function'
      ? (type: 'screen') => navigator.wakeLock.request(type)
      : undefined)
  if (!request) return () => undefined

  const getVisibility =
    env?.getVisibilityState ??
    (typeof document !== 'undefined' ? () => document.visibilityState : () => 'visible')
  const addListener =
    env?.addVisibilityListener ??
    (typeof document !== 'undefined'
      ? (fn: () => void) => document.addEventListener('visibilitychange', fn)
      : () => undefined)
  const removeListener =
    env?.removeVisibilityListener ??
    (typeof document !== 'undefined'
      ? (fn: () => void) => document.removeEventListener('visibilitychange', fn)
      : () => undefined)

  let stopped = false
  let acquiring = false
  let sentinel: WakeLockSentinelLike | null = null

  const acquire = async () => {
    if (stopped || acquiring || sentinel) return
    if (getVisibility() !== 'visible') return
    acquiring = true
    try {
      const lock = await request('screen')
      if (stopped) {
        await lock.release().catch(() => undefined)
        return
      }
      sentinel = lock
    } catch {
      // Browsers may reject wake lock under low battery or background tabs; ignore.
    } finally {
      acquiring = false
    }
  }

  const onVisibilityChange = () => {
    if (stopped) return
    if (getVisibility() === 'visible') {
      if (sentinel?.released) sentinel = null
      void acquire()
    } else if (sentinel) {
      const current = sentinel
      sentinel = null
      void current.release().catch(() => undefined)
    }
  }

  addListener(onVisibilityChange)
  void acquire()

  return () => {
    stopped = true
    removeListener(onVisibilityChange)
    const current = sentinel
    sentinel = null
    if (current) void current.release().catch(() => undefined)
  }
}

/** Keeps the screen awake while `active` is true (no-op if unsupported). */
export function useWakeLock(active: boolean): void {
  useEffect(() => {
    if (!active) return
    return startWakeLock()
  }, [active])
}
