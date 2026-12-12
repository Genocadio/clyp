const OWNER_CHANNEL_NAME = 'clyp-session-owner-v1'
const TAB_ID =
  typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
    ? crypto.randomUUID()
    : `tab-${Math.random().toString(36).slice(2)}-${Date.now()}`

interface StoredEnvelope<T> {
  data: T
  expiresAt?: number
}

interface OwnerMessage {
  type: 'ping' | 'pong'
  key: string
  from: string
}

const ownedKeys = new Set<string>()
let sharedChannel: BroadcastChannel | null = null

function getOwnerChannel(): BroadcastChannel | null {
  if (typeof window === 'undefined' || typeof BroadcastChannel === 'undefined') return null
  if (!sharedChannel) {
    try {
      sharedChannel = new BroadcastChannel(OWNER_CHANNEL_NAME)
      sharedChannel.addEventListener('message', (event: MessageEvent<OwnerMessage>) => {
        const msg = event.data
        if (!msg || msg.from === TAB_ID) return
        if (msg.type === 'ping' && ownedKeys.has(msg.key)) {
          sharedChannel?.postMessage({ type: 'pong', key: msg.key, from: TAB_ID } satisfies OwnerMessage)
        }
      })
    } catch {
      return null
    }
  }
  return sharedChannel
}

/**
 * Claims ownership of a persisted session key for the current tab so newly
 * opened sibling tabs do not hijack an already-open live room or link editor.
 */
export function claimSessionOwnership(key: string): () => void {
  ownedKeys.add(key)
  getOwnerChannel()
  return () => {
    ownedKeys.delete(key)
  }
}

/**
 * Checks whether another currently open tab owns `key`. Resolves in < 5ms when
 * another tab is active, or after `timeoutMs` when no other tab responds (e.g.
 * after a tab close or browser restart).
 */
export function isSessionOwnedByAnotherTab(key: string, timeoutMs = 120): Promise<boolean> {
  if (ownedKeys.has(key)) return Promise.resolve(false)
  const channel = getOwnerChannel()
  if (!channel) return Promise.resolve(false)

  return new Promise((resolve) => {
    let settled = false
    const finish = (owned: boolean) => {
      if (settled) return
      settled = true
      window.clearTimeout(timer)
      channel.removeEventListener('message', onMessage)
      resolve(owned)
    }
    const onMessage = (event: MessageEvent<OwnerMessage>) => {
      const msg = event.data
      if (msg && msg.type === 'pong' && msg.key === key && msg.from !== TAB_ID) {
        finish(true)
      }
    }
    const timer = window.setTimeout(() => finish(false), timeoutMs)
    channel.addEventListener('message', onMessage)
    try {
      channel.postMessage({ type: 'ping', key, from: TAB_ID } satisfies OwnerMessage)
    } catch {
      finish(false)
    }
  })
}

export function savePersistedSession<T>(key: string, data: T, expiresAtMs?: number): string | null {
  if (typeof window === 'undefined') return null
  const envelope: StoredEnvelope<T> = {
    data,
    ...(typeof expiresAtMs === 'number' && Number.isFinite(expiresAtMs) ? { expiresAt: expiresAtMs } : {}),
  }
  try {
    window.localStorage.setItem(key, JSON.stringify(envelope))
    try {
      window.sessionStorage.removeItem(key)
    } catch {
      // Ignore cleanup errors.
    }
    return null
  } catch (error) {
    return error instanceof Error ? error.message : 'Browser storage rejected the session.'
  }
}

export function loadPersistedSession<T>(key: string): T | null {
  if (typeof window === 'undefined') return null

  const readFrom = (storage: Storage): { found: boolean; value: T | null } => {
    let raw: string | null = null
    try {
      raw = storage.getItem(key)
    } catch {
      return { found: false, value: null }
    }
    if (!raw) return { found: false, value: null }
    try {
      const parsed = JSON.parse(raw) as unknown
      if (parsed && typeof parsed === 'object' && 'data' in parsed) {
        const env = parsed as StoredEnvelope<T>
        if (typeof env.expiresAt === 'number' && Number.isFinite(env.expiresAt) && Date.now() >= env.expiresAt) {
          storage.removeItem(key)
          return { found: true, value: null }
        }
        return { found: true, value: env.data }
      }
      // Legacy un-enveloped JSON stored previously in sessionStorage.
      return { found: true, value: parsed as T }
    } catch {
      try {
        storage.removeItem(key)
      } catch {
        // Ignore cleanup errors.
      }
      return { found: true, value: null }
    }
  }

  const fromLocal = readFrom(window.localStorage)
  if (fromLocal.found) return fromLocal.value

  const fromSession = readFrom(window.sessionStorage)
  if (fromSession.found) return fromSession.value

  return null
}

export function clearPersistedSession(key: string): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.removeItem(key)
  } catch {
    // Ignore storage errors.
  }
  try {
    window.sessionStorage.removeItem(key)
  } catch {
    // Ignore storage errors.
  }
}

export function hasPersistedSession(key: string): boolean {
  return loadPersistedSession<unknown>(key) !== null
}
