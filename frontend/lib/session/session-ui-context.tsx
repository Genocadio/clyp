'use client'

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { purgeExpiredRoomFiles } from './room-file-storage'

export type SessionMode = 'send' | 'receive'

export const ACTIVE_SHARE_SESSION_KEY = 'clyp.active-share-session.v1'
export const RECIPIENT_SHARE_SESSION_KEY = 'clyp.recipient-share-session.v1'
export const ROOM_SESSION_KEY = 'clyp.live-room.v1'
export const ROOM_RESERVATION_KEY = 'clyp.room-reservation.v1'
export const RECEIVE_ROOM_SESSION_KEY = 'clyp.live-room-recipient.v1'

const SESSION_STATE_EVENT = 'clyp:session-state'

interface SessionUiContextValue {
  activeMode: SessionMode | null
  hasComposeContent: boolean
  setHasComposeContent: (hasContent: boolean) => void
  roomStorageError: string | null
  clearRoomStorageError: () => void
}

const SessionUiContext = createContext<SessionUiContextValue | null>(null)

function readActiveMode(): SessionMode | null {
  try {
    if (window.sessionStorage.getItem(ACTIVE_SHARE_SESSION_KEY)) return 'send'
    if (window.sessionStorage.getItem(ROOM_SESSION_KEY)) return 'send'
    if (window.sessionStorage.getItem(RECIPIENT_SHARE_SESSION_KEY)) return 'receive'
    if (window.sessionStorage.getItem(RECEIVE_ROOM_SESSION_KEY)) return 'receive'
  } catch {
    return null
  }
  return null
}

export function publishSessionState(mode: SessionMode | null) {
  window.dispatchEvent(new CustomEvent<SessionMode | null>(SESSION_STATE_EVENT, { detail: mode }))
}

export function SessionUiProvider({ children }: { children: ReactNode }) {
  const [activeMode, setActiveMode] = useState<SessionMode | null>(null)
  const [hasComposeContent, setHasComposeContent] = useState(false)
  const [roomStorageError, setRoomStorageError] = useState<string | null>(null)

  useEffect(() => {
    setActiveMode(readActiveMode())
    let active = true
    if (typeof indexedDB !== 'undefined') {
      void purgeExpiredRoomFiles()
        .then(() => {
          if (active) setRoomStorageError(null)
        })
        .catch((error: unknown) => {
          if (active) {
            setRoomStorageError(error instanceof Error ? error.message : 'Could not clean expired room files.')
          }
        })
    }
    function handleSessionState(event: Event) {
      const mode = (event as CustomEvent<SessionMode | null>).detail
      setActiveMode(mode)
    }
    window.addEventListener(SESSION_STATE_EVENT, handleSessionState)
    return () => {
      active = false
      window.removeEventListener(SESSION_STATE_EVENT, handleSessionState)
    }
  }, [])

  const clearRoomStorageError = useCallback(() => setRoomStorageError(null), [])
  const value = useMemo(
    () => ({ activeMode, hasComposeContent, setHasComposeContent, roomStorageError, clearRoomStorageError }),
    [activeMode, hasComposeContent, roomStorageError, clearRoomStorageError],
  )
  return <SessionUiContext.Provider value={value}>{children}</SessionUiContext.Provider>
}

export function useSessionUi(): SessionUiContextValue {
  const value = useContext(SessionUiContext)
  if (!value) throw new Error('useSessionUi must be used inside SessionUiProvider.')
  return value
}
