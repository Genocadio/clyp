'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { useRouter } from 'next/navigation'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { useApi } from '@/lib/api/api-context'
import { followPendingRequests } from '@/lib/room-join-events'
import { ApiError } from '@/lib/api/client'
import type { CodeIssue, RoomCreatedResponse, RoomJoinRequest, Share } from '@/lib/api/types'
import { useManagementKeys } from '@/lib/auth/management-key-context'
import { useNearby, type NearbyDevice } from '@/lib/nearby/nearby-context'
import {
  clearPersistedSession,
  claimSessionOwnership,
  isSessionOwnedByAnotherTab,
  loadPersistedSession,
  savePersistedSession,
} from '@/lib/session/session-persistence'
import {
  ACTIVE_SHARE_SESSION_KEY,
  publishSessionState,
  ROOM_RESERVATION_KEY,
  ROOM_SESSION_KEY,
  useSessionUi,
} from '@/lib/session/session-ui-context'
import {
  clearRoomFiles,
  loadOutgoingRoomFiles,
  loadReceivedRoomFiles,
  purgeExpiredRoomFiles,
  retainRoomFilesUntil,
  saveOutgoingRoomFiles,
} from '@/lib/session/room-file-storage'
import type { ReceivedLiveFile } from './use-live-room'
import { AddContentStep } from './add-content-step'
import { ComposeForm, type ComposeDraft } from './compose-form'
import { LiveRoomPanel, type ConvertToLinkOptions } from './live-room-panel'
import { QuickSendPanel } from './quick-send-panel'
import {
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILES,
  MAX_DIRECT_FILE_BYTES,
  MAX_IN_MEMORY_DIRECT_BYTES,
  SHARE_ID_PATTERN,
} from '@/lib/validation'

type Step = 'compose' | 'content' | 'quick-send' | 'room'

interface RoomReservation {
  roomID: string
  roomCode: string
  participantToken: string
  pinSet?: boolean
}

interface ActiveRoom extends RoomReservation {
  files: File[]
  receivedFiles: ReceivedLiveFile[]
}

interface ActiveShare {
  shareId: string
  managementKey: string
  managementExpiresAt: string
  recoveryHash: string
  recoveryGenerated?: boolean
  sourceRoomID?: string
  share: Share
}

interface PersistedShareSession {
  shareId: string
  managementKey: string
  managementExpiresAt: string
  recoveryHash: string
  recoveryGenerated?: boolean
  sourceRoomID?: string
}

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
    const parsedExpiry = expiresAtIso ? Date.parse(expiresAtIso) : NaN
    const managementExpiry = Date.parse(session.managementExpiresAt)
    const expiresAtMs = Number.isFinite(parsedExpiry)
      ? parsedExpiry
      : Number.isFinite(managementExpiry)
        ? managementExpiry
        : undefined
    const errorMessage = savePersistedSession(ACTIVE_SHARE_SESSION_KEY, session, expiresAtMs)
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
    let errorMessage: string | null = null
    if (mode === 'session') {
      errorMessage = savePersistedSession(
        ROOM_SESSION_KEY,
        { ...room, phase: 'active', mode },
        Date.now() + 2 * 60 * 60 * 1000,
      )
      claimRoomOwner()
    } else {
      try {
        clearPersistedSession(ROOM_SESSION_KEY)
        releaseRoomOwner()
        window.sessionStorage.setItem(ROOM_SESSION_KEY, JSON.stringify({ ...room, phase: 'active', mode }))
      } catch (error) {
        errorMessage = error instanceof Error ? error.message : 'Could not save this session for refresh.'
      }
    }
    try {
      window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
    } catch (error) {
      errorMessage = error instanceof Error ? error.message : 'Could not clear the room reservation.'
    }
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
            setSessionPersistenceError(persistShareSession({
              shareId: resumeShareId,
              managementKey,
              managementExpiresAt: recoveryMetadata.managementExpiresAt,
              recoveryHash: recoveryMetadata.recoveryHash,
              recoveryGenerated: true,
            }))
            setActive({
              shareId: resumeShareId,
              managementKey,
              managementExpiresAt: recoveryMetadata.managementExpiresAt,
              recoveryHash: recoveryMetadata.recoveryHash,
              recoveryGenerated: true,
              share,
            })
            setDraft({
              files: [],
              noteTitle: 'Note',
              noteText: '',
              lifetimeSeconds: share.lifetime_seconds,
              pin: '',
            })
            setStep('content')
            codeIssueInFlight.current = false
            codeIssueCompleted.current = false
            if (share.status === 'active') void issueShareCode(managementKey, null)
            router.replace('/create')
          }
          return
        }

        const record = loadPersistedSession<PersistedShareSession>(ACTIVE_SHARE_SESSION_KEY)
        if (record && !(await isSessionOwnedByAnotherTab(ACTIVE_SHARE_SESSION_KEY))) {
          if (
            typeof record.shareId !== 'string' ||
            !SHARE_ID_PATTERN.test(record.shareId) ||
            typeof record.managementKey !== 'string' ||
            !record.managementKey ||
            typeof record.managementExpiresAt !== 'string' ||
            typeof record.recoveryHash !== 'string' ||
            (record.sourceRoomID !== undefined && typeof record.sourceRoomID !== 'string')
          ) {
            clearShareSession()
          } else {
            let share: Share | null = null
            try {
              const fetched = await api.getShare(record.shareId, record.managementKey)
              const validUntil = fetched.share.status === 'active' ? fetched.share.expires_at : fetched.share.upload_deadline
              if (
                (fetched.share.status === 'active' || fetched.share.status === 'pending') &&
                validUntil &&
                Date.parse(validUntil) > Date.now()
              ) {
                share = fetched.share
              } else {
                clearShareSession()
              }
            } catch (error) {
              if (error instanceof ApiError && [401, 403, 404, 410].includes(error.status)) {
                clearShareSession()
              } else {
                throw error
              }
            }
            if (share && activeEffect) {
              let resumedFiles: File[] = []
              let restoreWarning: string | null = null
              if (record.sourceRoomID) {
                try {
                  await purgeExpiredRoomFiles()
                  resumedFiles = await loadOutgoingRoomFiles(record.sourceRoomID)
                  if (resumedFiles.length === 0) {
                    restoreWarning = 'The converted files are no longer available locally. Select them again to resume the uploads.'
                  }
                } catch (error) {
                  restoreWarning =
                    `Could not restore files for the converted share: ${
                      error instanceof Error ? error.message : 'unknown error'
                    }. Select them again to continue.`
                }
              }
              if (!activeEffect) return
              setSessionWarning(restoreWarning)
              rememberKey(record.shareId, record.managementKey, {
                managementExpiresAt: record.managementExpiresAt,
                recoveryHash: record.recoveryHash,
              })
              persistShareSession(record, share.expires_at ?? share.upload_deadline ?? undefined)
              setActive({
                ...record,
                share,
              })
              setDraft({
                files: resumedFiles,
                noteTitle: 'Note',
                noteText: '',
                lifetimeSeconds: share.lifetime_seconds,
                pin: '',
              })
              setStep('content')
              setSessionPersistenceError(null)
              codeIssueInFlight.current = false
              codeIssueCompleted.current = false
              if (share.status === 'active') void issueShareCode(record.managementKey, null)
              return
            }
          }
        }

        const savedRoomRecord = loadPersistedSession<Partial<ActiveRoom> & { phase?: string; mode?: 'quick_send' | 'session' }>(
          ROOM_SESSION_KEY,
        )
        if (savedRoomRecord && !(await isSessionOwnedByAnotherTab(ROOM_SESSION_KEY))) {
          if (savedRoomRecord.phase === 'active' && savedRoomRecord.roomID && savedRoomRecord.roomCode && savedRoomRecord.participantToken) {
            if (activeEffect) {
              let files: File[] = []
              let receivedFiles: ReceivedLiveFile[] = []
              try {
                await purgeExpiredRoomFiles()
                clearRoomStorageError()
                const restoredFiles = await Promise.all([
                  loadOutgoingRoomFiles(savedRoomRecord.roomID),
                  loadReceivedRoomFiles(savedRoomRecord.roomID),
                ])
                files = restoredFiles[0]
                receivedFiles = restoredFiles[1]
              } catch (error) {
                setSessionPersistenceError(error instanceof Error ? error.message : 'Could not restore local room files.')
              }
              if (!activeEffect) return
              if (savedRoomRecord.mode !== 'quick_send') claimRoomOwner()
              setActiveRoom({
                roomID: savedRoomRecord.roomID,
                roomCode: savedRoomRecord.roomCode,
                participantToken: savedRoomRecord.participantToken,
                pinSet: savedRoomRecord.pinSet,
                files,
                receivedFiles,
              })
              setStep(savedRoomRecord.mode === 'quick_send' ? 'quick-send' : 'room')
              publishSessionState('send')
            }
            return
          }
          clearPersistedSession(ROOM_SESSION_KEY)
          releaseRoomOwner()
          publishSessionState(null)
        }

        const savedReservation = window.sessionStorage.getItem(ROOM_RESERVATION_KEY)
        if (savedReservation) {
          try {
            const record = JSON.parse(savedReservation) as RoomReservation
            await api.listRoomJoinRequests(record.roomID, record.participantToken)
            if (activeEffect) setReservation(record)
            return
          } catch (error) {
            if (error instanceof ApiError && (error.status === 404 || error.status === 410)) {
              window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
            } else {
              throw error
            }
          }
        }

        const created = await reserveRoom()
        if (activeEffect) saveReservation(created)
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

  async function setRoomPIN(pin: string) {
    if (!reservation) throw new Error('Your code is not ready yet.')
    await api.setRoomPIN(reservation.roomID, reservation.participantToken, pin)
    const updated = { ...reservation, pinSet: pin.length > 0 }
    window.sessionStorage.setItem(ROOM_RESERVATION_KEY, JSON.stringify(updated))
    setReservation(updated)
  }

  useEffect(() => {
    if (step !== 'compose' || !reservation) return
    // The server pushes the pending join list (and the room's expiry) over a
    // WebSocket while the code is reserved; no polling.
    const controller = new AbortController()
    const lostConnection = new Error('Lost the connection to the server. Reconnecting…')
    async function renewReservation() {
      window.sessionStorage.removeItem(ROOM_RESERVATION_KEY)
      setPendingRoomRequests([])
      setCreateError(null)
      try {
        const fresh = await reserveRoom()
        if (!controller.signal.aborted) saveReservation(fresh)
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
      // Only an error, as before: the room may be mid-activation by this page.
      onForbidden: () => setCreateError(new Error('This code can no longer be managed from this page. Reload to get a new one.')),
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
      onConnectionProblem: (problem) =>
        setCreateError((current: unknown) => (problem ? current ?? lostConnection : current === lostConnection ? null : current)),
    })
    return () => controller.abort()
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
      const recoveryMetadata = {
        managementExpiresAt: created.management_token_expires_at,
        recoveryHash: '',
      }
      rememberKey(share.id, created.management_token, recoveryMetadata)
      setSessionPersistenceError(persistShareSession({
        shareId: share.id,
        managementKey: created.management_token,
        ...recoveryMetadata,
        recoveryGenerated: false,
      }))
      setActive({
        shareId: share.id,
        managementKey: created.management_token,
        ...recoveryMetadata,
        recoveryGenerated: false,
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

  function filesForDraft(next: ComposeDraft): File[] {
    const files = [...next.files]
    if (next.noteText.trim()) {
      files.push(new File([next.noteText], `${next.noteTitle}.txt`, { type: 'text/plain' }))
    }
    return files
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
      if (files.some((file) => file.size > MAX_DIRECT_FILE_BYTES)) {
        throw new Error('Direct transfers support up to 10 GB per file.')
      }
      if (files.length > MAX_DIRECT_FILES) throw new Error(`Direct rooms support up to ${MAX_DIRECT_FILES} files.`)
      if (files.reduce((total, file) => total + file.size, 0) > MAX_DIRECT_BYTES) {
        throw new Error('Direct rooms support up to 20 GB in total.')
      }
      const cacheableFiles = files.filter((file) => file.size <= MAX_IN_MEMORY_DIRECT_BYTES)
      if (cacheableFiles.length > 0) {
        await purgeExpiredRoomFiles()
        clearRoomStorageError()
        await saveOutgoingRoomFiles(reservation.roomID, cacheableFiles)
      }
      try {
        await api.activateRoom(reservation.roomID, reservation.participantToken, 'quick_send')
      } catch (error) {
        if (files.length > 0) await clearRoomFiles(reservation.roomID)
        throw error
      }
      const room: ActiveRoom = { ...reservation, files, receivedFiles: [] }
      persistRoomSession(reservation, 'quick_send')
      setReservation(null)
      setPendingRoomRequests([])
      setActiveRoom(room)
      setStep('quick-send')
      if (invitePeer) {
        sendInvite(invitePeer.id, 'quick_send', targetCode, files.length)
      }
    } catch (error) {
      setCreateError(error)
    } finally {
      setBusy(false)
    }
  }

  async function inviteNearbyPeer(peer: NearbyDevice, draft: ComposeDraft | null) {
    if (!reservation) {
      setCreateError(new Error('Your code is not ready yet.'))
      return
    }
    if (draft) {
      await startDirect(draft, peer)
      return
    }
    const targetCode = reservation.roomCode
    setBusy(true)
    setCreateError(null)
    setSessionWarning(null)
    try {
      await api.activateRoom(reservation.roomID, reservation.participantToken, 'direct_session')
      const room: ActiveRoom = { ...reservation, files: [], receivedFiles: [] }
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
      if (files.some((file) => file.size > MAX_DIRECT_FILE_BYTES)) {
        throw new Error('Direct transfers support up to 10 GB per file.')
      }
      if (files.length > MAX_DIRECT_FILES) throw new Error(`Direct rooms support up to ${MAX_DIRECT_FILES} files.`)
      if (files.reduce((total, file) => total + file.size, 0) > MAX_DIRECT_BYTES) {
        throw new Error('Direct rooms support up to 20 GB in total.')
      }
      const cacheableFiles = files.filter((file) => file.size <= MAX_IN_MEMORY_DIRECT_BYTES)
      if (cacheableFiles.length > 0) {
        await purgeExpiredRoomFiles()
        clearRoomStorageError()
        await saveOutgoingRoomFiles(reservation.roomID, cacheableFiles)
      }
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

    const recoveryMetadata = {
      managementExpiresAt: created.management_token_expires_at,
      recoveryHash: '',
    }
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
      share,
    }
    rememberKey(share.id, created.management_token, recoveryMetadata)
    setSessionPersistenceError(persistShareSession({
      shareId: share.id,
      managementKey: created.management_token,
      ...recoveryMetadata,
      sourceRoomID,
    }))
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
            clearPersistedSession(ROOM_SESSION_KEY); releaseRoomOwner()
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
          setDraft({
            files,
            noteTitle: 'Note',
            noteText: '',
            lifetimeSeconds: options.lifetimeSeconds,
            pin: options.pin,
          })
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
      clearPersistedSession(ROOM_SESSION_KEY); releaseRoomOwner()
    } catch (error) {
      setSessionWarning(
        `The share link is ready, but the prior room session could not be cleared: ${
          error instanceof Error ? error.message : 'unknown error'
        }.`,
      )
    }
    setActive(convertedShare)
    setDraft({
      files,
      noteTitle: 'Note',
      noteText: '',
      lifetimeSeconds: options.lifetimeSeconds,
      pin: options.pin,
    })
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
    setSessionPersistenceError(persistShareSession({
      shareId: active.shareId,
      managementKey: active.managementKey,
      managementExpiresAt: active.managementExpiresAt,
      recoveryHash: active.recoveryHash,
    }))
    setSessionWarning(cleanupWarning)
    setActive((current) => current?.shareId === active.shareId
      ? { ...current, sourceRoomID: undefined }
      : current)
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
    clearPersistedSession(ROOM_SESSION_KEY)
    releaseRoomOwner()
    publishSessionState(null)
    setActiveRoom(null)
    setCreateError(null)
    setSessionPersistenceError(null)
    setSessionWarning(null)
    setStep('compose')
    void reserveRoom().then(saveReservation).catch(setCreateError)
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
    void reserveRoom().then(saveReservation).catch(setCreateError)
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
                <Alert tone="danger" role="alert">
                  Connection lost.
                </Alert>
              ) : (
                <ErrorAlert
                  error={createError}
                  onRetry={!reservation ? () => void reserveRoom().then(saveReservation).catch(setCreateError) : undefined}
                />
              )
            ) : null
          }
          onSubmit={startDirect}
          onCreateLink={createLink}
          onApproveRoomJoin={acceptRoomJoin}
          onRejectRoomJoin={rejectRoomJoin}
          onInviteNearbyPeer={(peer, draft) => void inviteNearbyPeer(peer, draft)}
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
            setActiveRoom((current) => current ? { ...current, files: [...current.files, ...files] } : current)
          }}
        />
      ) : null}

      {step === 'content' && active ? (
        <AddContentStep
          key={active.shareId}
          shareId={active.shareId}
          managementKey={active.managementKey}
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
