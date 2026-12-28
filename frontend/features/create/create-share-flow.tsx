'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { useRouter } from 'next/navigation'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'
import type { CodeIssue, RoomCreatedResponse, RoomJoinRequest, Share } from '@/lib/api/types'
import { useManagementKeys } from '@/lib/auth/management-key-context'
import { useNearby, type NearbyDevice } from '@/lib/nearby/nearby-context'
import { followPendingRequests } from '@/lib/room-join-events'
import { clearRoomFiles, retainRoomFilesUntil } from '@/lib/session/room-file-storage'
import { claimSessionOwnership, clearPersistedSession } from '@/lib/session/session-persistence'
import {
  ACTIVE_SHARE_SESSION_KEY,
  publishSessionState,
  ROOM_RESERVATION_KEY,
  ROOM_SESSION_KEY,
  useSessionUi,
} from '@/lib/session/session-ui-context'
import { canUseShareE2ee, generateShareKey } from '@/lib/share-e2ee'
import { SHARE_ID_PATTERN } from '@/lib/validation'
import { AddContentStep } from './add-content-step'
import { ComposeForm, type ComposeDraft } from './compose-form'
import { LiveRoomPanel, type ConvertToLinkOptions } from './live-room-panel'
import { QuickSendPanel } from './quick-send-panel'
import {
  cacheDirectRoomFiles,
  filesForDraft,
  persistRoomSessionRecord,
  persistShareSessionRecord,
  restorePersistedRoomSession,
  restorePersistedShareSession,
  validateDirectRoomFiles,
  type ActiveRoom,
  type ActiveShare,
  type PersistedShareSession,
  type RoomReservation,
} from './share-session-helpers'

type Step = 'compose' | 'content' | 'quick-send' | 'room'

export function CreateShareFlow() {
  const { api } = useApi()
  const router = useRouter()
  const { clearRoomStorageError } = useSessionUi()
  const { sendInvite } = useNearby()
  const { forgetKey, getKey, getRecoveryMetadata, rememberKey } = useManagementKeys()
  const [step, setStep] = useState<Step>('compose')
  const [busy, setBusy] = useState(false)
  const [createError, setCreateError] = useState<unknown>(null)
  const [draft, setDraft] = useState<ComposeDraft | null>(null)
  const [active, setActive] = useState<ActiveShare | null>(null)
  const [codeIssue, setCodeIssue] = useState<CodeIssue | null>(null)
  const [codeIssueError, setCodeIssueError] = useState<unknown>(null)
  const [codeIssuing, setCodeIssuing] = useState(false)
  const [sessionPersistenceError, setSessionPersistenceError] = useState<string | null>(null)
  const [sessionWarning, setSessionWarning] = useState<string | null>(null)
  const [activeRoom, setActiveRoom] = useState<ActiveRoom | null>(null)
  const [reservation, setReservation] = useState<RoomReservation | null>(null)
  const [linkReservation, setLinkReservation] = useState<RoomReservation | null>(null)
  const [pendingRoomRequests, setPendingRoomRequests] = useState<RoomJoinRequest[]>([])
  const [reconnecting, setReconnecting] = useState(false)
  const reservationPromise = useRef<Promise<RoomCreatedResponse> | null>(null)
  const codeIssueInFlight = useRef(false)
  const codeIssueCompleted = useRef(false)
  const shareOwnerReleaseRef = useRef<(() => void) | null>(null)
  const roomOwnerReleaseRef = useRef<(() => void) | null>(null)

  useEffect(() => () => {
    shareOwnerReleaseRef.current?.()
    shareOwnerReleaseRef.current = null
    roomOwnerReleaseRef.current?.()
    roomOwnerReleaseRef.current = null
  }, [])

  function claimShareOwner() {
    shareOwnerReleaseRef.current?.()
    shareOwnerReleaseRef.current = claimSessionOwnership(ACTIVE_SHARE_SESSION_KEY)
  }

  function releaseShareOwner() {
    shareOwnerReleaseRef.current?.()
    shareOwnerReleaseRef.current = null
  }

  function claimRoomOwner() {
    roomOwnerReleaseRef.current?.()
    roomOwnerReleaseRef.current = claimSessionOwnership(ROOM_SESSION_KEY)
  }

  function releaseRoomOwner() {
    roomOwnerReleaseRef.current?.()
    roomOwnerReleaseRef.current = null
  }

  function persistShareSession(session: PersistedShareSession, expiresAtIso?: string): string | null {
    const errorMessage = persistShareSessionRecord(session, expiresAtIso)
    claimShareOwner()
    publishSessionState('send')
    return errorMessage
  }

  function clearShareSession() {
    clearPersistedSession(ACTIVE_SHARE_SESSION_KEY)
    releaseShareOwner()
    publishSessionState(null)
  }

  function persistRoomSession(room: RoomReservation, mode: 'quick_send' | 'session' = 'session') {
    const errorMessage = persistRoomSessionRecord(room, mode, claimRoomOwner, releaseRoomOwner)
    setSessionPersistenceError(errorMessage)
    publishSessionState('send')
  }

  useEffect(() => {
    let activeEffect = true
    async function initialize() {
      const resumeShareId = new URLSearchParams(window.location.search).get('resume')
      try {
        if (resumeShareId) {
          const managementKey = SHARE_ID_PATTERN.test(resumeShareId) ? getKey(resumeShareId) : undefined
          const recoveryMetadata = getRecoveryMetadata(resumeShareId)
          if (!managementKey || !recoveryMetadata) {
            router.replace('/manage')
            return
          }
          const { share } = await api.getShare(resumeShareId, managementKey)
          const validUntil = share.status === 'active' ? share.expires_at : share.upload_deadline
          const resumableStatus = share.status === 'active' || share.status === 'pending'
          if (!resumableStatus || !validUntil || Date.parse(validUntil) <= Date.now()) {
            window.location.replace(`/manage/${encodeURIComponent(resumeShareId)}`)
            return
          }
          if (activeEffect) {
            rememberKey(resumeShareId, managementKey, recoveryMetadata)
            setSessionPersistenceError(
              persistShareSession({
                shareId: resumeShareId,
                managementKey,
                managementExpiresAt: recoveryMetadata.managementExpiresAt,
                recoveryHash: recoveryMetadata.recoveryHash,
                recoveryGenerated: true,
              }),
            )
            setActive({
              shareId: resumeShareId,
              managementKey,
              managementExpiresAt: recoveryMetadata.managementExpiresAt,
              recoveryHash: recoveryMetadata.recoveryHash,
              recoveryGenerated: true,
              share,
            })
            setDraft({ files: [], noteTitle: 'Note', noteText: '', lifetimeSeconds: share.lifetime_seconds, pin: '' })
            setStep('content')
            codeIssueInFlight.current = false
            codeIssueCompleted.current = false
            if (share.status === 'active') void issueShareCode(managementKey, null)
            router.replace('/create')
          }
          return
        }

        const restoredShare = await restorePersistedShareSession(api, clearShareSession)
        if (restoredShare && activeEffect) {
          const { record, share, resumedFiles, restoreWarning } = restoredShare
          setSessionWarning(restoreWarning)
          rememberKey(record.shareId, record.managementKey, {
            managementExpiresAt: record.managementExpiresAt,
            recoveryHash: record.recoveryHash,
          })
          persistShareSession(record, share.expires_at ?? share.upload_deadline ?? undefined)
          setActive({ ...record, share })
          setDraft({ files: resumedFiles, noteTitle: 'Note', noteText: '', lifetimeSeconds: share.lifetime_seconds, pin: '' })
          setStep('content')
          setSessionPersistenceError(null)
          codeIssueInFlight.current = false
          codeIssueCompleted.current = false
          if (share.status === 'active') void issueShareCode(record.managementKey, null)
          return
        }

        const restoredRoom = await restorePersistedRoomSession(clearRoomStorageError, () => {
          clearPersistedSession(ROOM_SESSION_KEY)
          releaseRoomOwner()
          publishSessionState(null)
        })
        if (restoredRoom && activeEffect) {
          if (restoredRoom.storageError) setSessionPersistenceError(restoredRoom.storageError)
          if (restoredRoom.mode !== 'quick_send') claimRoomOwner()
          setActiveRoom(restoredRoom.room)
          setStep(restoredRoom.mode === 'quick_send' ? 'quick-send' : 'room')
          publishSessionState('send')
          return
        }

        const savedReservation = window.sessionStorage.getItem(ROOM_RESERVATION_KEY)
        if (savedReservation) {
          try {
            const record = JSON.parse(savedReservation) as RoomReservation
            await api.listRoomJoinRequests(record.roomID, record.participantToken)
            if (activeEffect) setReservation(record)
            return
          } catch (error) {
            if (
              error instanceof ApiError &&
              (error.status === 403 || error.status === 404 || error.status === 410 || error.code === 'network_error')
            ) {
              window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
            } else {
              throw error
            }
          }
        }

        const created = await reserveRoomWithRetry(() => activeEffect)
        if (activeEffect && created) saveReservation(created)
      } catch (error) {
        if (activeEffect) {
          if (resumeShareId && SHARE_ID_PATTERN.test(resumeShareId)) {
            window.location.replace(`/manage/${encodeURIComponent(resumeShareId)}`)
          } else {
            setCreateError(error)
          }
        }
      }
    }
    void initialize()
    return () => {
      activeEffect = false
    }
  }, [])

  function saveReservation(created: RoomCreatedResponse): RoomReservation {
    const roomCode = created.room.code
    if (!roomCode) throw new Error('The server did not allocate a room code.')
    const next = {
      roomID: created.room.id,
      roomCode,
      participantToken: created.participant_token,
      pinSet: false,
    }
    window.sessionStorage.setItem(ROOM_RESERVATION_KEY, JSON.stringify(next))
    setReservation(next)
    setCreateError(null)
    return next
  }

  function reserveRoom(): Promise<RoomCreatedResponse> {
    if (!reservationPromise.current) {
      reservationPromise.current = api.createRoom().finally(() => {
        reservationPromise.current = null
      })
    }
    return reservationPromise.current
  }

  async function reserveRoomWithRetry(isActive: () => boolean = () => true): Promise<RoomCreatedResponse | null> {
    const delays = [1000, 2000, 4000]
    let lastError: unknown = null
    for (let attempt = 0; attempt <= delays.length; attempt++) {
      if (!isActive()) return null
      try {
        return await reserveRoom()
      } catch (error) {
        lastError = error
        const transient = error instanceof ApiError && (error.code === 'network_error' || error.status >= 500)
        if (!transient || attempt === delays.length) throw error
        await new Promise((resolve) => window.setTimeout(resolve, delays[attempt]))
      }
    }
    throw lastError
  }

  async function setRoomPIN(pin: string) {
    if (!reservation) throw new Error('Your code is not ready yet.')
    await api.setRoomPIN(reservation.roomID, reservation.participantToken, pin)
    const updated = { ...reservation, pinSet: pin.length > 0 }
    window.sessionStorage.setItem(ROOM_RESERVATION_KEY, JSON.stringify(updated))
    setReservation(updated)
  }

  useEffect(() => {
    if (step !== 'compose' || reservation) return
    let activeEffect = true
    const tryRecover = () => {
      if (!activeEffect || document.hidden) return
      void reserveRoomWithRetry(() => activeEffect)
        .then((fresh) => {
          if (activeEffect && fresh) saveReservation(fresh)
        })
        .catch((error) => {
          if (activeEffect) setCreateError(error)
        })
    }
    window.addEventListener('online', tryRecover)
    document.addEventListener('visibilitychange', tryRecover)
    return () => {
      activeEffect = false
      window.removeEventListener('online', tryRecover)
      document.removeEventListener('visibilitychange', tryRecover)
    }
  }, [reservation, step])

  useEffect(() => {
    if (step !== 'compose' || !reservation) {
      setReconnecting(false)
      return
    }
    const controller = new AbortController()
    async function renewReservation() {
      window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
      setPendingRoomRequests([])
      setCreateError(null)
      setReconnecting(false)
      try {
        const fresh = await reserveRoomWithRetry(() => !controller.signal.aborted)
        if (!controller.signal.aborted && fresh) saveReservation(fresh)
      } catch (reserveError) {
        if (!controller.signal.aborted) setCreateError(reserveError)
      }
    }
    followPendingRequests({
      url: api.roomPendingEventsUrl(reservation.roomID),
      participantToken: reservation.participantToken,
      signal: controller.signal,
      onRequests: setPendingRoomRequests,
      onGone: () => void renewReservation(),
      onForbidden: () => void renewReservation(),
      checkOnce: async () => {
        try {
          return (await api.listRoomJoinRequests(reservation.roomID, reservation.participantToken)).requests
        } catch (error) {
          if (
            error instanceof ApiError &&
            (error.status === 404 || error.status === 410 || error.code === 'room_expired' || error.code === 'room_unavailable')
          ) {
            throw new Error('room_unavailable')
          }
          throw error
        }
      },
      onConnectionProblem: (problem) => setReconnecting(problem),
    })
    return () => {
      controller.abort()
      setReconnecting(false)
    }
  }, [api, reservation, step])

  async function createLink(next: ComposeDraft) {
    if (!reservation) {
      setCreateError(new Error('Your code is not ready yet.'))
      return
    }
    if (pendingRoomRequests.length > 0) {
      setCreateError(new Error('Accept or reject the pending connection request before creating a link.'))
      return
    }
    setBusy(true)
    setCreateError(null)
    setSessionWarning(null)
    setDraft(next)
    setLinkReservation(reservation)
    try {
      const created = await api.createShare(next.lifetimeSeconds)
      let share = created.share
      if (next.pin) {
        share = (await api.updateShare(share.id, created.management_token, { pin: next.pin })).share
      }
      const shareKey = next.encryptLink && canUseShareE2ee() ? generateShareKey() : undefined
      const recoveryMetadata = { managementExpiresAt: created.management_token_expires_at, recoveryHash: '' }
      rememberKey(share.id, created.management_token, recoveryMetadata)
      setSessionPersistenceError(
        persistShareSession({
          shareId: share.id,
          managementKey: created.management_token,
          ...recoveryMetadata,
          recoveryGenerated: false,
          shareKey,
        }),
      )
      setActive({
        shareId: share.id,
        managementKey: created.management_token,
        ...recoveryMetadata,
        recoveryGenerated: false,
        shareKey,
        share,
      })
      setCodeIssue(null)
      setCodeIssueError(null)
      codeIssueInFlight.current = false
      codeIssueCompleted.current = false
      setStep('content')
    } catch (error) {
      setCreateError(error)
    } finally {
      setBusy(false)
    }
  }

  async function startDirect(next: ComposeDraft, invitePeer?: NearbyDevice) {
    if (!reservation) {
      setCreateError(new Error('Your code is not ready yet.'))
      return
    }
    const targetCode = reservation.roomCode
    setBusy(true)
    setCreateError(null)
    setSessionWarning(null)
    try {
      const files = filesForDraft(next)
      validateDirectRoomFiles(files)
      await cacheDirectRoomFiles(reservation.roomID, files, clearRoomStorageError)
      try {
        await api.activateRoom(reservation.roomID, reservation.participantToken, 'quick_send')
      } catch (error) {
        if (files.length > 0) await clearRoomFiles(reservation.roomID)
        throw error
      }
      const room: ActiveRoom = { ...reservation, files, receivedFiles: [] }
      window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
      persistRoomSession(reservation, 'quick_send')
      setReservation(null)
      setPendingRoomRequests([])
      setActiveRoom(room)
      setStep('quick-send')
      if (invitePeer) sendInvite(invitePeer.id, 'quick_send', targetCode, files.length)
    } catch (error) {
      setCreateError(error)
    } finally {
      setBusy(false)
    }
  }

  async function inviteNearbyPeer(peer: NearbyDevice, nextDraft: ComposeDraft | null) {
    if (!reservation) {
      setCreateError(new Error('Your code is not ready yet.'))
      return
    }
    if (nextDraft) {
      await startDirect(nextDraft, peer)
      return
    }
    const targetCode = reservation.roomCode
    setBusy(true)
    setCreateError(null)
    setSessionWarning(null)
    try {
      await api.activateRoom(reservation.roomID, reservation.participantToken, 'direct_session')
      const room: ActiveRoom = { ...reservation, files: [], receivedFiles: [] }
      window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
      persistRoomSession(reservation, 'session')
      setReservation(null)
      setPendingRoomRequests([])
      setActiveRoom(room)
      setStep('room')
      sendInvite(peer.id, 'session', targetCode, 0)
    } catch (error) {
      setCreateError(error)
    } finally {
      setBusy(false)
    }
  }

  async function acceptRoomJoin(requestID: string, next: ComposeDraft) {
    if (!reservation) return
    setBusy(true)
    setCreateError(null)
    setSessionWarning(null)
    try {
      const files = filesForDraft(next)
      validateDirectRoomFiles(files)
      await cacheDirectRoomFiles(reservation.roomID, files, clearRoomStorageError)
      const isQuickSend = files.length > 0
      try {
        if (isQuickSend) {
          await api.activateRoom(reservation.roomID, reservation.participantToken, 'quick_send')
        } else {
          await api.decideRoomJoin(reservation.roomID, requestID, reservation.participantToken, 'approve')
        }
      } catch (error) {
        if (files.length > 0) await clearRoomFiles(reservation.roomID)
        throw error
      }
      const room: ActiveRoom = { ...reservation, files, receivedFiles: [] }
      window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
      persistRoomSession(reservation, isQuickSend ? 'quick_send' : 'session')
      setReservation(null)
      setPendingRoomRequests([])
      setActiveRoom(room)
      setStep(isQuickSend ? 'quick-send' : 'room')
    } catch (error) {
      setCreateError(error)
    } finally {
      setBusy(false)
    }
  }

  async function convertRoomToLink(options: ConvertToLinkOptions) {
    if (!activeRoom) throw new Error('The direct room is no longer active.')
    if (activeRoom.files.length === 0) throw new Error('Add at least one file before creating a share link.')

    const files = [...activeRoom.files]
    setSessionWarning(null)
    const created = await api.createShare(options.lifetimeSeconds)
    let share = created.share
    if (options.pin) {
      share = (await api.updateShare(share.id, created.management_token, { pin: options.pin })).share
    }

    const shareKey = options.encryptLink && canUseShareE2ee() ? generateShareKey() : undefined
    const recoveryMetadata = { managementExpiresAt: created.management_token_expires_at, recoveryHash: '' }
    const sourceRoomID = activeRoom.roomID
    const uploadDeadline = Date.parse(created.share.upload_deadline ?? created.share.expires_at ?? '')
    const retainUntil = Number.isFinite(uploadDeadline)
      ? uploadDeadline
      : Date.now() + (options.lifetimeSeconds + 24 * 60 * 60) * 1000
    let retentionWarning: string | null = null
    try {
      await retainRoomFilesUntil(sourceRoomID, retainUntil)
    } catch (error) {
      retentionWarning = `Could not extend local file retention for the converted share: ${
        error instanceof Error ? error.message : 'unknown error'
      }.`
    }
    const convertedShare: ActiveShare = {
      shareId: share.id,
      managementKey: created.management_token,
      ...recoveryMetadata,
      sourceRoomID,
      shareKey,
      share,
    }
    rememberKey(share.id, created.management_token, recoveryMetadata)
    setSessionPersistenceError(
      persistShareSession({
        shareId: share.id,
        managementKey: created.management_token,
        ...recoveryMetadata,
        sourceRoomID,
        shareKey,
      }),
    )
    setSessionWarning(retentionWarning)

    let boundCode: CodeIssue | null = null
    try {
      boundCode = await api.bindRoomCodeToShare(activeRoom.roomID, activeRoom.participantToken, created.management_token)
    } catch (bindError) {
      try {
        await api.closeRoom(activeRoom.roomID, activeRoom.participantToken)
      } catch (closeError) {
        try {
          await api.deleteShare(share.id, created.management_token)
          clearShareSession()
          forgetKey(share.id)
          setSessionPersistenceError(null)
          publishSessionState('send')
        } catch (rollbackError) {
          let roomSessionWarning = ''
          try {
            clearPersistedSession(ROOM_SESSION_KEY)
            releaseRoomOwner()
          } catch (error) {
            roomSessionWarning = ` The prior room session could not be cleared: ${
              error instanceof Error ? error.message : 'unknown error'
            }.`
          }
          setSessionWarning(
            `The share link was created, but the direct room could not be closed or rolled back: ${
              rollbackError instanceof Error ? rollbackError.message : 'unknown error'
            }. The link is available below.${roomSessionWarning}${retentionWarning ? ` ${retentionWarning}` : ''}`,
          )
          setActive(convertedShare)
          setActiveRoom(null)
          setDraft({ files, noteTitle: 'Note', noteText: '', lifetimeSeconds: options.lifetimeSeconds, pin: options.pin })
          setLinkReservation(null)
          setCodeIssue(null)
          setCodeIssueError(null)
          setStep('content')
          return
        }
        throw closeError ?? bindError
      }
    }

    try {
      clearPersistedSession(ROOM_SESSION_KEY)
      releaseRoomOwner()
    } catch (error) {
      setSessionWarning(
        `The share link is ready, but the prior room session could not be cleared: ${
          error instanceof Error ? error.message : 'unknown error'
        }.`,
      )
    }
    setActive(convertedShare)
    setDraft({ files, noteTitle: 'Note', noteText: '', lifetimeSeconds: options.lifetimeSeconds, pin: options.pin })
    setActiveRoom(null)
    setLinkReservation(null)
    setCodeIssue(boundCode)
    setCodeIssueError(null)
    codeIssueInFlight.current = false
    codeIssueCompleted.current = Boolean(boundCode)
    setStep('content')
  }

  const finishConvertedUpload = useCallback(async () => {
    if (!active?.sourceRoomID) return
    const sourceRoomID = active.sourceRoomID
    let cleanupWarning: string | null = null
    try {
      await clearRoomFiles(sourceRoomID)
    } catch (error) {
      cleanupWarning = `Uploaded files are safe, but local direct-room files could not be cleared: ${
        error instanceof Error ? error.message : 'unknown error'
      }`
    }
    setSessionPersistenceError(
      persistShareSession({
        shareId: active.shareId,
        managementKey: active.managementKey,
        managementExpiresAt: active.managementExpiresAt,
        recoveryHash: active.recoveryHash,
        shareKey: active.shareKey,
      }),
    )
    setSessionWarning(cleanupWarning)
    setActive((current) => (current?.shareId === active.shareId ? { ...current, sourceRoomID: undefined } : current))
  }, [active])

  async function rejectRoomJoin(requestID: string) {
    if (!reservation) return
    try {
      await api.decideRoomJoin(reservation.roomID, requestID, reservation.participantToken, 'reject')
      setPendingRoomRequests((current) => current.filter((request) => request.id !== requestID))
    } catch (error) {
      setCreateError(error)
    }
  }

  function leaveRoom() {
    window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
    clearPersistedSession(ROOM_SESSION_KEY)
    releaseRoomOwner()
    publishSessionState(null)
    setActiveRoom(null)
    setReservation(null)
    setPendingRoomRequests([])
    setCreateError(null)
    setSessionPersistenceError(null)
    setSessionWarning(null)
    setStep('compose')
    void reserveRoomWithRetry()
      .then((fresh) => {
        if (fresh) saveReservation(fresh)
      })
      .catch(setCreateError)
  }

  function exitLiveRoom() {
    const room = activeRoom
    leaveRoom()
    if (!room) return
    void api.closeRoom(room.roomID, room.participantToken).catch((error: unknown) => {
      if (error instanceof ApiError && ['forbidden', 'room_expired', 'room_unavailable'].includes(error.code)) return
      setCreateError(error)
    })
  }

  async function clearActiveShareLocalState(current: ActiveShare) {
    if (current.sourceRoomID) {
      try {
        await clearRoomFiles(current.sourceRoomID)
      } catch (error) {
        setCreateError(error)
      }
    }
    clearShareSession()
    window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
    clearPersistedSession(ROOM_SESSION_KEY)
    releaseRoomOwner()
    forgetKey(current.shareId)
    setActive(null)
    setDraft(null)
    setCodeIssue(null)
    setCodeIssueError(null)
    setSessionPersistenceError(null)
    setSessionWarning(null)
    setReservation(null)
    setLinkReservation(null)
    setPendingRoomRequests([])
    codeIssueInFlight.current = false
    codeIssueCompleted.current = false
    setStep('compose')
    void reserveRoomWithRetry()
      .then((fresh) => {
        if (fresh) saveReservation(fresh)
      })
      .catch(setCreateError)
  }

  async function leaveShareActive(recoveryGenerated: boolean) {
    if (!active) return
    await api.detachShare(active.shareId, active.managementKey, recoveryGenerated)
    await clearActiveShareLocalState(active)
  }

  async function endShareSession() {
    if (!active) return
    await api.deleteShare(active.shareId, active.managementKey)
    await clearActiveShareLocalState(active)
  }

  function roomCodeBound() {
    window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
    setReservation(null)
    setLinkReservation(null)
    setPendingRoomRequests([])
  }

  async function issueShareCode(managementKey: string, room: RoomReservation | null) {
    if (codeIssueInFlight.current || codeIssueCompleted.current) return
    codeIssueInFlight.current = true
    setCodeIssuing(true)
    setCodeIssueError(null)
    try {
      let issued: CodeIssue
      if (room) {
        try {
          issued = await api.bindRoomCodeToShare(room.roomID, room.participantToken, managementKey)
        } catch {
          issued = await api.issueAccessCode(managementKey, false)
          try {
            await api.releaseRoomReservation(room.roomID, room.participantToken)
          } catch (error) {
            if (!(error instanceof ApiError && (error.status === 404 || error.status === 410))) throw error
          }
        }
      } else {
        issued = await api.issueAccessCode(managementKey, false)
      }
      setCodeIssue(issued)
      codeIssueCompleted.current = true
      if (room) roomCodeBound()
    } catch (error) {
      setCodeIssueError(error)
    } finally {
      codeIssueInFlight.current = false
      setCodeIssuing(false)
    }
  }

  function updateShare(share: Share) {
    setActive((current) => {
      if (!current) return current
      const next = { ...current, share }
      persistShareSession(
        {
          shareId: next.shareId,
          managementKey: next.managementKey,
          managementExpiresAt: next.managementExpiresAt,
          recoveryHash: next.recoveryHash,
          recoveryGenerated: next.recoveryGenerated,
          sourceRoomID: next.sourceRoomID,
          shareKey: next.shareKey,
        },
        share.expires_at ?? share.upload_deadline ?? undefined,
      )
      return next
    })
    if (share.status === 'active' && active && !codeIssue && !codeIssuing) {
      void issueShareCode(active.managementKey, linkReservation)
    }
  }

  const unknownOutcome = createError instanceof ApiError && createError.code === 'network_error'
  const retryReservation = !reservation
    ? () => {
        setCreateError(null)
        void reserveRoomWithRetry()
          .then((fresh) => {
            if (fresh) saveReservation(fresh)
          })
          .catch(setCreateError)
      }
    : undefined

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {step === 'compose' ? (
        <ComposeForm
          busy={busy}
          reservation={reservation}
          pendingRoomRequests={pendingRoomRequests}
          onSetRoomPIN={setRoomPIN}
          error={
            createError ? (
              unknownOutcome ? (
                <Alert tone="warning" role="alert" title="Connection interrupted">
                  <p>Could not reach the server. Check your connection and try again.</p>
                  {retryReservation ? (
                    <Button variant="outline" size="lg" className="mt-3 h-11 px-4" onClick={retryReservation}>
                      Try again
                    </Button>
                  ) : null}
                </Alert>
              ) : (
                <ErrorAlert error={createError} onRetry={retryReservation} />
              )
            ) : reconnecting ? (
              <Alert tone="warning" role="status">
                Reconnecting to server…
              </Alert>
            ) : null
          }
          onSubmit={startDirect}
          onCreateLink={createLink}
          onApproveRoomJoin={acceptRoomJoin}
          onRejectRoomJoin={rejectRoomJoin}
          onInviteNearbyPeer={(peer, nextDraft) => void inviteNearbyPeer(peer, nextDraft)}
        />
      ) : null}

      {step === 'quick-send' && activeRoom ? (
        <QuickSendPanel
          roomID={activeRoom.roomID}
          roomCode={activeRoom.roomCode}
          participantToken={activeRoom.participantToken}
          files={activeRoom.files}
          api={api}
          pinRequired={Boolean(activeRoom.pinSet)}
          onConvertToLink={convertRoomToLink}
          onUpgradeToSession={() => {
            persistRoomSession(activeRoom, 'session')
            setStep('room')
          }}
          onCancel={leaveRoom}
          onComplete={leaveRoom}
        />
      ) : null}

      {step === 'room' && activeRoom ? (
        <LiveRoomPanel
          roomID={activeRoom.roomID}
          roomCode={activeRoom.roomCode}
          participantToken={activeRoom.participantToken}
          isHost
          files={activeRoom.files}
          initialReceivedFiles={activeRoom.receivedFiles}
          api={api}
          sessionPersistenceError={sessionPersistenceError}
          pinRequired={Boolean(activeRoom.pinSet)}
          onConvertToLink={convertRoomToLink}
          onLeave={leaveRoom}
          onExitRoom={exitLiveRoom}
          onFilesAdded={(files) => {
            setActiveRoom((current) => (current ? { ...current, files: [...current.files, ...files] } : current))
          }}
        />
      ) : null}

      {step === 'content' && active ? (
        <AddContentStep
          key={active.shareId}
          shareId={active.shareId}
          managementKey={active.managementKey}
          shareKey={active.shareKey}
          recoveryGenerated={Boolean(active.recoveryGenerated)}
          share={active.share}
          files={draft?.files ?? []}
          note={draft?.noteText.trim() ? { title: draft.noteTitle, text: draft.noteText } : null}
          sessionPersistenceError={sessionPersistenceError}
          sessionWarning={sessionWarning}
          codeIssue={codeIssue}
          codeError={codeIssueError}
          codeIssuing={codeIssuing}
          onIssueCode={() => void issueShareCode(active.managementKey, linkReservation)}
          onShareChange={updateShare}
          onLeaveActive={leaveShareActive}
          onEndSession={endShareSession}
          onConvertedFilesUploaded={active.sourceRoomID ? finishConvertedUpload : undefined}
        />
      ) : null}
    </div>
  )
}
