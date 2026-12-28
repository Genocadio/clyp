'use client'

import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useApi } from '@/lib/api/api-context'
import { useSessionUi } from '@/lib/session/session-ui-context'

export interface NearbyDevice {
  id: string
  name: string
  device_type: 'phone' | 'tablet' | 'desktop'
  browser: string
  status: 'available' | 'in_room' | 'busy'
  room_code?: string
  scope: 'lan' | 'network'
}

export interface NearbyInvite {
  from: string
  fromName: string
  fromDeviceType: 'phone' | 'tablet' | 'desktop'
  mode: 'quick_send' | 'session'
  code: string
  fileCount: number
}

interface NearbyServerMessage {
  type: string
  self?: NearbyDevice
  peers?: NearbyDevice[]
  from?: string
  from_name?: string
  from_device_type?: 'phone' | 'tablet' | 'desktop'
  to?: string
  mode?: 'quick_send' | 'session'
  code?: string
  file_count?: number
  accepted?: boolean
  message?: string
}

interface NearbyContextValue {
  self: NearbyDevice | null
  peers: NearbyDevice[]
  incomingInvite: NearbyInvite | null
  acceptedInviteCode: string | null
  notice: string | null
  sendInvite: (to: string, mode: 'quick_send' | 'session', code: string, fileCount: number) => void
  setSoloRoomCode: (code: string | null) => void
  joinNearbyRoom: (code: string) => void
  acceptInvite: () => void
  declineInvite: () => void
  consumeAcceptedInviteCode: () => void
  clearNotice: () => void
}

const NearbyContext = createContext<NearbyContextValue | null>(null)

const RECONNECT_MS = 2500
const DEVICE_NAME_STORAGE_KEY = 'clyp.nearby-device-name.v1'
const TAB_CLIENT_ID_STORAGE_KEY = 'clyp.nearby-tab-id.v1'

let fallbackTabClientId = ''

function readOrCreateTabClientId(): string {
  if (typeof window === 'undefined') return ''
  try {
    const existing = (window.sessionStorage.getItem(TAB_CLIENT_ID_STORAGE_KEY) ?? '').trim()
    if (existing) return existing
    const generated =
      typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
        ? crypto.randomUUID()
        : `tab-${Math.random().toString(36).slice(2)}-${Date.now()}`
    window.sessionStorage.setItem(TAB_CLIENT_ID_STORAGE_KEY, generated)
    return generated
  } catch {
    if (!fallbackTabClientId) {
      fallbackTabClientId =
        typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
          ? crypto.randomUUID()
          : `tab-${Math.random().toString(36).slice(2)}-${Date.now()}`
    }
    return fallbackTabClientId
  }
}

function readStoredDeviceName(): string {
  if (typeof window === 'undefined') return ''
  try {
    return (window.localStorage.getItem(DEVICE_NAME_STORAGE_KEY) ?? '').trim().slice(0, 32)
  } catch {
    return ''
  }
}

function writeStoredDeviceName(name: string) {
  if (typeof window === 'undefined' || !name.trim()) return
  try {
    window.localStorage.setItem(DEVICE_NAME_STORAGE_KEY, name.trim().slice(0, 32))
  } catch {
    // Ignore storage errors.
  }
}

function filterSelfPeers(
  peers: NearbyDevice[],
  selfId: string | null,
  ownRoomCode: string | null,
): NearbyDevice[] {
  return peers.filter((peer) => {
    if (selfId && peer.id === selfId) return false
    if (ownRoomCode && peer.room_code && peer.room_code === ownRoomCode) return false
    return true
  })
}

export function NearbyProvider({ children }: { children: ReactNode }) {
  const { api } = useApi()
  const { activeMode } = useSessionUi()
  const [self, setSelf] = useState<NearbyDevice | null>(null)
  const [rawPeers, setRawPeers] = useState<NearbyDevice[]>([])
  const [incomingInvite, setIncomingInvite] = useState<NearbyInvite | null>(null)
  const [acceptedInviteCode, setAcceptedInviteCode] = useState<string | null>(null)
  const [soloRoomCode, setSoloRoomCodeState] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const socketRef = useRef<WebSocket | null>(null)
  const selfIdRef = useRef<string | null>(null)
  const presenceRef = useRef<{ status: 'available' | 'in_room' | 'busy'; room_code?: string }>({
    status: activeMode ? 'busy' : 'available',
  })
  const noticeTimerRef = useRef<number | null>(null)

  const peers = useMemo(
    () => filterSelfPeers(rawPeers, self?.id ?? null, soloRoomCode),
    [rawPeers, self?.id, soloRoomCode],
  )

  const showNotice = useCallback((message: string) => {
    if (noticeTimerRef.current !== null) window.clearTimeout(noticeTimerRef.current)
    setNotice(message)
    noticeTimerRef.current = window.setTimeout(() => {
      setNotice(null)
      noticeTimerRef.current = null
    }, 4500)
  }, [])

  const clearNotice = useCallback(() => {
    if (noticeTimerRef.current !== null) window.clearTimeout(noticeTimerRef.current)
    noticeTimerRef.current = null
    setNotice(null)
  }, [])

  useEffect(() => {
    const nextPresence: { status: 'available' | 'in_room' | 'busy'; room_code?: string } = soloRoomCode
      ? { status: 'in_room', room_code: soloRoomCode }
      : activeMode
        ? { status: 'busy' }
        : { status: 'available' }
    presenceRef.current = nextPresence
    const socket = socketRef.current
    if (socket && socket.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify({ type: 'status', ...nextPresence }))
    }
    if (nextPresence.status !== 'available') {
      setIncomingInvite(null)
    }
  }, [activeMode, soloRoomCode])

  useEffect(() => {
    let active = true
    let reconnectTimer = 0
    const clientId = readOrCreateTabClientId()

    function closeCurrentSocket() {
      const existing = socketRef.current
      socketRef.current = null
      if (existing && (existing.readyState === WebSocket.CONNECTING || existing.readyState === WebSocket.OPEN)) {
        try {
          existing.close(1000, 'closing')
        } catch {
          // Ignore close errors.
        }
      }
    }

    function connect() {
      if (!active) return
      closeCurrentSocket()
      let nextSocket: WebSocket
      try {
        const storedName = readStoredDeviceName()
        nextSocket = new WebSocket(api.nearbyWsUrl(storedName || undefined, clientId || undefined))
      } catch {
        reconnectTimer = window.setTimeout(connect, RECONNECT_MS)
        return
      }
      socketRef.current = nextSocket

      nextSocket.onopen = () => {
        if (!active || socketRef.current !== nextSocket) {
          nextSocket.close()
          return
        }
        if (presenceRef.current.status !== 'available') {
          nextSocket.send(JSON.stringify({ type: 'status', ...presenceRef.current }))
        }
      }

      nextSocket.onmessage = (event) => {
        if (!active || socketRef.current !== nextSocket) return
        try {
          const msg = JSON.parse(String(event.data)) as NearbyServerMessage
          if (msg.type === 'welcome') {
            if (msg.self?.name) writeStoredDeviceName(msg.self.name)
            selfIdRef.current = msg.self?.id ?? null
            setSelf(msg.self ?? null)
            setRawPeers(msg.peers ?? [])
          } else if (msg.type === 'peers') {
            setRawPeers(msg.peers ?? [])
          } else if (msg.type === 'invite' && msg.from && msg.code && msg.mode) {
            if (msg.from === selfIdRef.current) return
            if (presenceRef.current.status !== 'available') return
            setIncomingInvite({
              from: msg.from,
              fromName: msg.from_name ?? 'Nearby device',
              fromDeviceType: msg.from_device_type ?? 'desktop',
              mode: msg.mode,
              code: msg.code,
              fileCount: msg.file_count ?? 0,
            })
          } else if (msg.type === 'invite_response') {
            const name = msg.from_name ?? 'Nearby device'
            if (msg.accepted === false) {
              showNotice(`${name} declined the request.`)
            }
          } else if (msg.type === 'invite_error' && msg.message) {
            showNotice(msg.message)
          }
        } catch {
          // Ignore malformed nearby presence frames.
        }
      }

      nextSocket.onclose = () => {
        if (socketRef.current !== nextSocket) return
        socketRef.current = null
        if (!active) return
        setRawPeers([])
        reconnectTimer = window.setTimeout(connect, RECONNECT_MS)
      }

      nextSocket.onerror = () => {
        // onclose handles reconnect.
      }
    }

    function handlePageHide() {
      closeCurrentSocket()
    }

    function handleWake() {
      if (!active || document.hidden) return
      const current = socketRef.current
      if (current && (current.readyState === WebSocket.OPEN || current.readyState === WebSocket.CONNECTING)) return
      if (reconnectTimer) {
        window.clearTimeout(reconnectTimer)
        reconnectTimer = 0
      }
      connect()
    }

    window.addEventListener('pagehide', handlePageHide)
    window.addEventListener('beforeunload', handlePageHide)
    window.addEventListener('online', handleWake)
    document.addEventListener('visibilitychange', handleWake)
    connect()
    return () => {
      active = false
      window.removeEventListener('pagehide', handlePageHide)
      window.removeEventListener('beforeunload', handlePageHide)
      window.removeEventListener('online', handleWake)
      document.removeEventListener('visibilitychange', handleWake)
      if (reconnectTimer) window.clearTimeout(reconnectTimer)
      if (noticeTimerRef.current !== null) window.clearTimeout(noticeTimerRef.current)
      closeCurrentSocket()
    }
  }, [api, showNotice])

  const sendInvite = useCallback((to: string, mode: 'quick_send' | 'session', code: string, fileCount: number) => {
    const socket = socketRef.current
    if (!socket || socket.readyState !== WebSocket.OPEN) {
      showNotice('Nearby connection is not ready yet.')
      return
    }
    socket.send(JSON.stringify({ type: 'invite', to, mode, code, file_count: fileCount }))
  }, [showNotice])

  const setSoloRoomCode = useCallback((code: string | null) => {
    setSoloRoomCodeState(code)
  }, [])

  const joinNearbyRoom = useCallback((code: string) => {
    setAcceptedInviteCode(code)
  }, [])

  const acceptInvite = useCallback(() => {
    setIncomingInvite((current) => {
      if (!current) return null
      const socket = socketRef.current
      if (socket && socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: 'invite_response', to: current.from, accepted: true }))
      }
      setAcceptedInviteCode(current.code)
      return null
    })
  }, [])

  const declineInvite = useCallback(() => {
    setIncomingInvite((current) => {
      if (!current) return null
      const socket = socketRef.current
      if (socket && socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: 'invite_response', to: current.from, accepted: false }))
      }
      return null
    })
  }, [])

  const consumeAcceptedInviteCode = useCallback(() => {
    setAcceptedInviteCode(null)
  }, [])

  const value = useMemo<NearbyContextValue>(
    () => ({
      self,
      peers,
      incomingInvite,
      acceptedInviteCode,
      notice,
      sendInvite,
      setSoloRoomCode,
      joinNearbyRoom,
      acceptInvite,
      declineInvite,
      consumeAcceptedInviteCode,
      clearNotice,
    }),
    [
      self,
      peers,
      incomingInvite,
      acceptedInviteCode,
      notice,
      sendInvite,
      setSoloRoomCode,
      joinNearbyRoom,
      acceptInvite,
      declineInvite,
      consumeAcceptedInviteCode,
      clearNotice,
    ],
  )

  return <NearbyContext.Provider value={value}>{children}</NearbyContext.Provider>
}

export function useNearby(): NearbyContextValue {
  const value = useContext(NearbyContext)
  if (!value) throw new Error('useNearby must be used inside NearbyProvider.')
  return value
}
