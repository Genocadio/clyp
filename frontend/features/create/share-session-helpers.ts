import { ApiError, type ApiClient } from '@/lib/api/client'
import type { Share } from '@/lib/api/types'
import {
  clearPersistedSession,
  isSessionOwnedByAnotherTab,
  loadPersistedSession,
  savePersistedSession,
} from '@/lib/session/session-persistence'
import {
  ACTIVE_SHARE_SESSION_KEY,
  ROOM_RESERVATION_KEY,
  ROOM_SESSION_KEY,
} from '@/lib/session/session-ui-context'
import {
  loadOutgoingRoomFiles,
  loadReceivedRoomFiles,
  purgeExpiredRoomFiles,
  saveOutgoingRoomFiles,
} from '@/lib/session/room-file-storage'
import {
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILES,
  MAX_DIRECT_FILE_BYTES,
  MAX_IN_MEMORY_DIRECT_BYTES,
  SHARE_ID_PATTERN,
} from '@/lib/validation'
import type { ComposeDraft } from './compose-form'
import type { ReceivedLiveFile } from './use-live-room'

export interface RoomReservation {
  roomID: string
  roomCode: string
  participantToken: string
  pinSet?: boolean
}

export interface ActiveRoom extends RoomReservation {
  files: File[]
  receivedFiles: ReceivedLiveFile[]
}

export interface ActiveShare {
  shareId: string
  managementKey: string
  managementExpiresAt: string
  recoveryHash: string
  recoveryGenerated?: boolean
  sourceRoomID?: string
  /** Optional client-side E2EE key kept only in this tab and the share link #k= fragment. */
  shareKey?: string
  share: Share
}

export interface PersistedShareSession {
  shareId: string
  managementKey: string
  managementExpiresAt: string
  recoveryHash: string
  recoveryGenerated?: boolean
  sourceRoomID?: string
  shareKey?: string
}

export function filesForDraft(next: ComposeDraft): File[] {
  const files = [...next.files]
  if (next.noteText.trim()) {
    files.push(new File([next.noteText], `${next.noteTitle}.txt`, { type: 'text/plain' }))
  }
  return files
}

export function validateDirectRoomFiles(files: File[]): void {
  if (files.some((file) => file.size > MAX_DIRECT_FILE_BYTES)) {
    throw new Error('Direct transfers support up to 10 GB per file.')
  }
  if (files.length > MAX_DIRECT_FILES) {
    throw new Error(`Direct rooms support up to ${MAX_DIRECT_FILES} files.`)
  }
  if (files.reduce((total, file) => total + file.size, 0) > MAX_DIRECT_BYTES) {
    throw new Error('Direct rooms support up to 20 GB in total.')
  }
}

export async function cacheDirectRoomFiles(
  roomID: string,
  files: File[],
  clearRoomStorageError: () => void,
): Promise<void> {
  const cacheableFiles = files.filter((file) => file.size <= MAX_IN_MEMORY_DIRECT_BYTES)
  if (cacheableFiles.length > 0) {
    await purgeExpiredRoomFiles()
    clearRoomStorageError()
    await saveOutgoingRoomFiles(roomID, cacheableFiles)
  }
}

export function persistShareSessionRecord(session: PersistedShareSession, expiresAtIso?: string): string | null {
  const parsedExpiry = expiresAtIso ? Date.parse(expiresAtIso) : NaN
  const managementExpiry = Date.parse(session.managementExpiresAt)
  const expiresAtMs = Number.isFinite(parsedExpiry)
    ? parsedExpiry
    : Number.isFinite(managementExpiry)
      ? managementExpiry
      : undefined
  return savePersistedSession(ACTIVE_SHARE_SESSION_KEY, session, expiresAtMs)
}

export function persistRoomSessionRecord(
  room: RoomReservation,
  mode: 'quick_send' | 'session',
  onClaimRoomOwner: () => void,
  onReleaseRoomOwner: () => void,
): string | null {
  let errorMessage: string | null = null
  if (mode === 'session') {
    errorMessage = savePersistedSession(
      ROOM_SESSION_KEY,
      { ...room, phase: 'active', mode },
      Date.now() + 2 * 60 * 60 * 1000,
    )
    onClaimRoomOwner()
  } else {
    try {
      clearPersistedSession(ROOM_SESSION_KEY)
      onReleaseRoomOwner()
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
  return errorMessage
}

export interface RestoredShareResult {
  record: PersistedShareSession
  share: Share
  resumedFiles: File[]
  restoreWarning: string | null
}

/** Validates and restores a persisted active link-share session for this tab, if any. */
export async function restorePersistedShareSession(
  api: ApiClient,
  onClearShareSession: () => void,
): Promise<RestoredShareResult | null> {
  const record = loadPersistedSession<PersistedShareSession>(ACTIVE_SHARE_SESSION_KEY)
  if (!record || (await isSessionOwnedByAnotherTab(ACTIVE_SHARE_SESSION_KEY))) return null
  if (
    typeof record.shareId !== 'string' ||
    !SHARE_ID_PATTERN.test(record.shareId) ||
    typeof record.managementKey !== 'string' ||
    !record.managementKey ||
    typeof record.managementExpiresAt !== 'string' ||
    typeof record.recoveryHash !== 'string' ||
    (record.sourceRoomID !== undefined && typeof record.sourceRoomID !== 'string')
  ) {
    onClearShareSession()
    return null
  }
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
      onClearShareSession()
      return null
    }
  } catch (error) {
    if (error instanceof ApiError && [401, 403, 404, 410].includes(error.status)) {
      onClearShareSession()
      return null
    }
    throw error
  }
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
      restoreWarning = `Could not restore files for the converted share: ${
        error instanceof Error ? error.message : 'unknown error'
      }. Select them again to continue.`
    }
  }
  return { record, share, resumedFiles, restoreWarning }
}

export interface RestoredRoomResult {
  room: ActiveRoom
  mode: 'quick_send' | 'session'
  storageError: string | null
}

/** Restores a persisted live-room or quick-send session for this tab, if any. */
export async function restorePersistedRoomSession(
  clearRoomStorageError: () => void,
  onClearInvalidRoom: () => void,
): Promise<RestoredRoomResult | null> {
  const savedRoomRecord = loadPersistedSession<Partial<ActiveRoom> & { phase?: string; mode?: 'quick_send' | 'session' }>(
    ROOM_SESSION_KEY,
  )
  if (!savedRoomRecord || (await isSessionOwnedByAnotherTab(ROOM_SESSION_KEY))) return null
  if (
    savedRoomRecord.phase === 'active' &&
    savedRoomRecord.roomID &&
    savedRoomRecord.roomCode &&
    savedRoomRecord.participantToken
  ) {
    let files: File[] = []
    let receivedFiles: ReceivedLiveFile[] = []
    let storageError: string | null = null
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
      storageError = error instanceof Error ? error.message : 'Could not restore local room files.'
    }
    return {
      room: {
        roomID: savedRoomRecord.roomID,
        roomCode: savedRoomRecord.roomCode,
        participantToken: savedRoomRecord.participantToken,
        pinSet: savedRoomRecord.pinSet,
        files,
        receivedFiles,
      },
      mode: savedRoomRecord.mode === 'quick_send' ? 'quick_send' : 'session',
      storageError,
    }
  }
  onClearInvalidRoom()
  return null
}
