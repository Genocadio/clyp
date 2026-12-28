'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { X } from 'lucide-react'
import { Alert } from '@/components/ui/alert'
import { ApprovalGate } from '@/features/access/approval-gate'
import { CodeForm } from '@/features/access/code-form'
import { RecipientItems } from '@/features/access/recipient-items'
import { LiveRoomPanel } from '@/features/create/live-room-panel'
import { QuickReceivePanel } from '@/features/access/quick-receive-panel'
import { RoomApprovalWait } from '@/features/create/room-approval-wait'
import { useApi } from '@/lib/api/api-context'
import { useNearby, type NearbyDevice } from '@/lib/nearby/nearby-context'
import { ApiError } from '@/lib/api/client'
import type { RecipientSession, ResolveResult, RoomJoinResponse } from '@/lib/api/types'
import { extractShareKeyFromHash } from '@/lib/share-e2ee'
import type { ScanTarget } from './qr-scanner-sheet'
import {
  claimSessionOwnership,
  clearPersistedSession,
  isSessionOwnedByAnotherTab,
  loadPersistedSession,
  savePersistedSession,
} from '@/lib/session/session-persistence'
import {
  publishSessionState,
  RECEIVE_ROOM_SESSION_KEY,
  RECIPIENT_SHARE_SESSION_KEY,
  useSessionUi,
} from '@/lib/session/session-ui-context'
import {
  loadOutgoingRoomFiles,
  loadReceivedRoomFiles,
  purgeExpiredRoomFiles,
} from '@/lib/session/room-file-storage'
import type { ReceivedLiveFile } from '@/features/create/use-live-room'

interface ResolvedCode {
  code: string
  resolution: ResolveResult
}

interface PersistedRoomSession {
  phase?: string
  mode?: 'quick_send' | 'session'
  isHost?: boolean
  code?: string
  roomID?: string
  participantToken?: string
  statusToken?: string
  response?: RoomJoinResponse
}

interface ReceiveFlowProps {
  /** Set on /s/{shareId}, or after scanning a share link, so the code must belong to that share. */
  expectedShareId?: string
}

export function ReceiveFlow({ expectedShareId }: ReceiveFlowProps) {
  const { api } = useApi()
  const { clearRoomStorageError } = useSessionUi()
  const { acceptedInviteCode, consumeAcceptedInviteCode, sendInvite } = useNearby()
  const [linkShareId, setLinkShareId] = useState<string | undefined>(expectedShareId)
  const [shareKey, setShareKey] = useState<string | undefined>(undefined)
  const [resolved, setResolved] = useState<ResolvedCode | null>(null)
  const [session, setSession] = useState<RecipientSession | null>(null)
  const [initialCode, setInitialCode] = useState('')
  const [roomJoin, setRoomJoin] = useState<{ code: string; response: RoomJoinResponse } | null>(null)
  const [sessionPersistenceError, setSessionPersistenceError] = useState<string | null>(null)
  const [liveRoom, setLiveRoom] = useState<{
    roomID: string
    roomCode: string
    participantToken: string
    isHost?: boolean
    files: File[]
    receivedFiles: ReceivedLiveFile[]
  } | null>(null)
  const [quickReceive, setQuickReceive] = useState<{
    roomID: string
    roomCode: string
    participantToken: string
  } | null>(null)
  const [toast, setToast] = useState<{ id: number; message: string } | null>(null)
  const toastTimer = useRef<number | null>(null)
  const toastSequence = useRef(0)

  const showToast = useCallback((message: string) => {
    if (!message) return
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
    const id = ++toastSequence.current
    setToast({ id, message })
    toastTimer.current = window.setTimeout(() => {
      setToast((current) => (current?.id === id ? null : current))
      toastTimer.current = null
    }, 5000)
  }, [])

  useEffect(() => () => {
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
  }, [])

  useEffect(() => {
    if (!acceptedInviteCode) return
    setInitialCode(acceptedInviteCode)
    consumeAcceptedInviteCode()
  }, [acceptedInviteCode, consumeAcceptedInviteCode])

  const receiveRoomOwnerReleaseRef = useRef<(() => void) | null>(null)

  useEffect(() => () => {
    receiveRoomOwnerReleaseRef.current?.()
    receiveRoomOwnerReleaseRef.current = null
  }, [])

  const clearReceiveRoomSession = useCallback(() => {
    clearPersistedSession(RECEIVE_ROOM_SESSION_KEY)
    receiveRoomOwnerReleaseRef.current?.()
    receiveRoomOwnerReleaseRef.current = null
  }, [])

  const persistReceiveRoom = useCallback((record: PersistedRoomSession) => {
    if (record.phase === 'active' && record.mode !== 'quick_send') {
      const errorMessage = savePersistedSession(
        RECEIVE_ROOM_SESSION_KEY,
        record,
        Date.now() + 2 * 60 * 60 * 1000,
      )
      receiveRoomOwnerReleaseRef.current?.()
      receiveRoomOwnerReleaseRef.current = claimSessionOwnership(RECEIVE_ROOM_SESSION_KEY)
      setSessionPersistenceError(errorMessage)
    } else {
      clearPersistedSession(RECEIVE_ROOM_SESSION_KEY)
      receiveRoomOwnerReleaseRef.current?.()
      receiveRoomOwnerReleaseRef.current = null
      try {
        window.sessionStorage.setItem(RECEIVE_ROOM_SESSION_KEY, JSON.stringify(record))
        setSessionPersistenceError(null)
      } catch (error) {
        setSessionPersistenceError(error instanceof Error ? error.message : 'Could not save this session for refresh.')
      }
    }
    publishSessionState('receive')
  }, [])

  useEffect(() => {
    let activeEffect = true
    async function initialize() {
      const savedRecipient = window.sessionStorage.getItem(RECIPIENT_SHARE_SESSION_KEY)
      const hashShareKey = extractShareKeyFromHash(window.location.hash)
      if (hashShareKey && activeEffect) {
        setShareKey(hashShareKey)
        window.history.replaceState(null, '', `${window.location.pathname}${window.location.search}`)
      }
      if (savedRecipient) {
        let record: (RecipientSession & { share_key?: string }) | null = null
        try {
          record = JSON.parse(savedRecipient) as RecipientSession & { share_key?: string }
        } catch {
          record = null
        }
        if (
          record?.share_id &&
          record.capability_token &&
          record.expires_at &&
          Date.parse(record.expires_at) > Date.now()
        ) {
          if (activeEffect) {
            if (hashShareKey) {
              record.share_key = hashShareKey
              try {
                window.sessionStorage.setItem(RECIPIENT_SHARE_SESSION_KEY, JSON.stringify(record))
              } catch {
                // Best effort; key is held in memory for this tab.
              }
            }
            if (record.share_key) setShareKey(record.share_key)
            setSession(record)
            publishSessionState('receive')
          }
          return
        }
        window.sessionStorage.removeItem(RECIPIENT_SHARE_SESSION_KEY)
        publishSessionState(null)
      }

      const record = loadPersistedSession<PersistedRoomSession>(RECEIVE_ROOM_SESSION_KEY)
      if (record && !(await isSessionOwnedByAnotherTab(RECEIVE_ROOM_SESSION_KEY))) {
        if (record.phase === 'active' && record.code && record.roomID && record.participantToken) {
          let files: File[] = []
          let receivedFiles: ReceivedLiveFile[] = []
          try {
            await purgeExpiredRoomFiles()
            clearRoomStorageError()
            const restoredFiles = await Promise.all([
              loadOutgoingRoomFiles(record.roomID),
              loadReceivedRoomFiles(record.roomID),
            ])
            files = restoredFiles[0]
            receivedFiles = restoredFiles[1]
          } catch (error) {
            if (activeEffect) {
              setSessionPersistenceError(error instanceof Error ? error.message : 'Could not restore local room files.')
            }
          }
          if (activeEffect) {
            if (record.mode !== 'quick_send') {
              receiveRoomOwnerReleaseRef.current?.()
              receiveRoomOwnerReleaseRef.current = claimSessionOwnership(RECEIVE_ROOM_SESSION_KEY)
            }
            setLiveRoom({
              roomID: record.roomID,
              roomCode: record.code,
              participantToken: record.participantToken,
              isHost: Boolean(record.isHost),
              files,
              receivedFiles,
            })
            publishSessionState('receive')
          }
          return
        }
        if (record.phase === 'pending' && record.code && record.statusToken && record.response?.request) {
          if (activeEffect) {
            setRoomJoin({ code: record.code, response: record.response })
            publishSessionState('receive')
          }
          return
        }
        clearReceiveRoomSession()
        publishSessionState(null)
      }

      const hashParams = new URLSearchParams(window.location.hash.replace(/^#/, ''))
      const rawCode = hashParams.get('code') ?? hashParams.get('room') ?? ''
      const code = /^\d{6,7}$/.test(rawCode) ? rawCode : ''
      if (!code || !activeEffect) return
      setInitialCode(code)
      window.history.replaceState(null, '', `${window.location.pathname}${window.location.search}`)
    }
    void initialize()
    return () => {
      activeEffect = false
    }
  }, [clearRoomStorageError])

  function reset() {
    setResolved(null)
    setSession(null)
    setShareKey(undefined)
    setRoomJoin(null)
    setLiveRoom(null)
    clearReceiveRoomSession()
    window.sessionStorage.removeItem(RECIPIENT_SHARE_SESSION_KEY)
    setSessionPersistenceError(null)
    publishSessionState(null)
  }

  const handleResolved = useCallback((code: string, resolution: ResolveResult) => {
    setInitialCode('')
    setResolved({ code, resolution })
  }, [])

  const handleRoomRequested = useCallback((code: string, response: RoomJoinResponse) => {
    setInitialCode('')
    if (response.request.mode === 'quick_send' && response.request.status === 'approved') {
      setQuickReceive({
        roomID: response.request.room_id,
        roomCode: code,
        participantToken: response.participant_token,
      })
      publishSessionState('receive')
      return
    }
    if (response.request.status === 'approved') {
      const room = {
        roomID: response.request.room_id,
        roomCode: code,
        participantToken: response.participant_token,
        files: [],
        receivedFiles: [],
      }
      persistReceiveRoom({
        phase: 'active',
        code: room.roomCode,
        roomID: room.roomID,
        participantToken: room.participantToken,
      })
      setLiveRoom(room)
      return
    }
    setRoomJoin({ code, response })
    persistReceiveRoom({
      phase: 'pending',
      code,
      response,
      statusToken: response.status_token,
    })
  }, [persistReceiveRoom])

  const inviteNearbyPeer = useCallback(async (peer: NearbyDevice) => {
    try {
      const created = await api.createRoom()
      const roomCode = created.room.code ?? ''
      await api.activateRoom(created.room.id, created.participant_token, 'direct_session')
      const room = {
        roomID: created.room.id,
        roomCode,
        participantToken: created.participant_token,
        isHost: true,
        files: [],
        receivedFiles: [],
      }
      persistReceiveRoom({
        phase: 'active',
        isHost: true,
        code: room.roomCode,
        roomID: room.roomID,
        participantToken: room.participantToken,
      })
      setLiveRoom(room)
      if (roomCode) sendInvite(peer.id, 'session', roomCode, 0)
    } catch (error) {
      showToast(error instanceof Error ? error.message : 'Could not connect to that device.')
    }
  }, [api, persistReceiveRoom, sendInvite, showToast])

  const handleClaimed = useCallback((claimed: RecipientSession) => {
    setSession(claimed)
    try {
      const persisted = shareKey ? { ...claimed, share_key: shareKey } : claimed
      window.sessionStorage.setItem(RECIPIENT_SHARE_SESSION_KEY, JSON.stringify(persisted))
      setSessionPersistenceError(null)
    } catch (error) {
      setSessionPersistenceError(error instanceof Error ? error.message : 'Could not save this session for refresh.')
    }
    publishSessionState('receive')
  }, [shareKey])

  const handleScanned = useCallback((target: ScanTarget) => {
    if ('roomCode' in target) {
      setInitialCode(target.roomCode)
      return
    }
    setLinkShareId(target.shareId)
    if (target.shareKey) setShareKey(target.shareKey)
  }, [])

  const leaveLiveRoom = useCallback(() => {
    setLiveRoom(null)
    setRoomJoin(null)
    setSessionPersistenceError(null)
    clearReceiveRoomSession()
    publishSessionState(null)
  }, [clearReceiveRoomSession])

  const exitLiveRoom = useCallback(() => {
    const room = liveRoom
    leaveLiveRoom()
    if (!room) return
    void api.closeRoom(room.roomID, room.participantToken).catch((error: unknown) => {
      if (error instanceof ApiError && ['forbidden', 'room_expired', 'room_unavailable'].includes(error.code)) return
      setSessionPersistenceError(error instanceof Error ? error.message : 'Could not close the room.')
    })
  }, [api, leaveLiveRoom, liveRoom])

  if (session) {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3">
        {sessionPersistenceError ? (
          <Alert tone="danger" role="alert">
            This session could not be saved for refresh: {sessionPersistenceError}. It will end if you reload this tab.
          </Alert>
        ) : null}
        <RecipientItems session={session} shareKey={shareKey} onEnd={reset} />
      </div>
    )
  }

  if (quickReceive) {
    return (
      <QuickReceivePanel
        roomID={quickReceive.roomID}
        participantToken={quickReceive.participantToken}
        api={api}
        onUpgradeToSession={(receivedFiles) => {
          const room = {
            roomID: quickReceive.roomID,
            roomCode: quickReceive.roomCode,
            participantToken: quickReceive.participantToken,
            files: [],
            receivedFiles,
          }
          persistReceiveRoom({
            phase: 'active',
            code: room.roomCode,
            roomID: room.roomID,
            participantToken: room.participantToken,
          })
          setQuickReceive(null)
          setLiveRoom(room)
        }}
        onDone={() => {
          setQuickReceive(null)
          setSessionPersistenceError(null)
          clearReceiveRoomSession()
          publishSessionState(null)
        }}
      />
    )
  }

  if (liveRoom) {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3">
        {sessionPersistenceError ? (
          <Alert tone="danger" role="alert">
            This session could not be saved for refresh: {sessionPersistenceError}.
          </Alert>
        ) : null}
        <LiveRoomPanel
          roomID={liveRoom.roomID}
          roomCode={liveRoom.roomCode}
          participantToken={liveRoom.participantToken}
          isHost={Boolean(liveRoom.isHost)}
          files={liveRoom.files}
          initialReceivedFiles={liveRoom.receivedFiles}
          api={api}
          onLeave={leaveLiveRoom}
          onExitRoom={exitLiveRoom}
          onFilesAdded={(files) => setLiveRoom((current) => current ? { ...current, files: [...current.files, ...files] } : current)}
        />
      </div>
    )
  }

  if (roomJoin) {
    const { request, status_token: statusToken, participant_token: participantToken } = roomJoin.response
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3">
        {sessionPersistenceError ? (
          <Alert tone="danger" role="alert">
            This connection request could not be saved for refresh: {sessionPersistenceError}.
          </Alert>
        ) : null}
        <RoomApprovalWait
          api={api}
          request={request}
          statusToken={statusToken}
          onApproved={(approvedRequest) => {
            if (approvedRequest.mode === 'quick_send') {
              setQuickReceive({
                roomID: approvedRequest.room_id,
                roomCode: roomJoin.code,
                participantToken,
              })
              setRoomJoin(null)
              clearReceiveRoomSession()
              publishSessionState('receive')
              return
            }
            const room = {
              roomID: request.room_id,
              roomCode: roomJoin.code,
              participantToken,
              files: [],
              receivedFiles: [],
            }
            persistReceiveRoom({
              phase: 'active',
              code: room.roomCode,
              roomID: room.roomID,
              participantToken: room.participantToken,
            })
            setLiveRoom(room)
            setRoomJoin(null)
          }}
          onRejected={(reason) => {
            setRoomJoin(null)
            setInitialCode('')
            setSessionPersistenceError(null)
            clearReceiveRoomSession()
            publishSessionState(null)
            showToast(reason)
          }}
          onCancel={() => {
            setRoomJoin(null)
            setInitialCode('')
            setSessionPersistenceError(null)
            clearReceiveRoomSession()
            publishSessionState(null)
          }}
        />
      </div>
    )
  }

  if (resolved) {
    return (
      <ApprovalGate
        code={resolved.code}
        resolution={resolved.resolution}
        onClaimed={handleClaimed}
        onUseDifferentCode={reset}
      />
    )
  }

  return (
    <>
      {toast ? (
        <div className="pointer-events-none fixed inset-x-0 top-4 z-[100] flex justify-center px-4">
          <div
            role="alert"
            aria-live="assertive"
            className="pointer-events-auto flex max-w-lg items-center gap-3 rounded-2xl border border-destructive/30 bg-surface px-4 py-3 text-sm text-foreground shadow-xl"
          >
            <span className="min-w-0 flex-1">{toast.message}</span>
            <button
              type="button"
              aria-label="Dismiss notification"
              className="grid size-8 shrink-0 place-items-center rounded-full hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onClick={() => {
                if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
                toastTimer.current = null
                setToast(null)
              }}
            >
              <X className="size-4" aria-hidden />
            </button>
          </div>
        </div>
      ) : null}
      <CodeForm
        expectedShareId={linkShareId}
        initialCode={initialCode}
        onScanned={handleScanned}
        onRoomRequested={handleRoomRequested}
        onResolved={handleResolved}
        onInviteNearbyPeer={(peer) => void inviteNearbyPeer(peer)}
      />
    </>
  )
}
