import type { IncomingFileProgress, LiveFileProgress, LiveRoomState, ReceivedLiveFile } from '../use-live-room'
import type { RoomFileTransferMessageData } from '../room-file-transfer-message'
import type { RoomNoteMessageData } from '../room-note-message'

export type RoomActivityItem =
  | { id: string; createdAt: number; kind: 'note'; note: RoomNoteMessageData }
  | { id: string; createdAt: number; kind: 'transfer'; transfer: RoomFileTransferMessageData }
  | { id: string; createdAt: number; kind: 'received'; file: ReceivedLiveFile; peerLabel: string }

export function isRoomNote(name: string): boolean {
  return /^Note(?:-\d+)?\.txt$/i.test(name)
}

export function noteTimestamp(name: string): number {
  const timestamp = /^Note-(\d+)\.txt$/i.exec(name)?.[1]
  return timestamp ? Number(timestamp) : 0
}

export function downloadBlobFile(name: string, blob: Blob): void {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name
  anchor.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
}

export function getSelfVisual(state: LiveRoomState, selfName: string | null): { title: string; className: string } {
  const sending = state.sentFiles.some((file) => file.status === 'sending' || file.status === 'verifying')
  const receiving = state.incomingFiles.length > 0
  const disconnected = state.connection !== 'connected'
  const label = disconnected ? 'Disconnected' : sending ? 'Sending' : receiving ? 'Receiving' : 'Connected'
  const className = disconnected
    ? 'bg-muted text-muted-foreground opacity-45 grayscale'
    : sending
      ? 'bg-blue-500 text-white ring-2 ring-blue-400/50'
      : receiving
        ? 'bg-emerald-500 text-white ring-2 ring-emerald-400/50'
        : 'bg-primary text-primary-foreground'
  return { title: `${selfName ? `You (${selfName})` : 'You'} · ${label}`, className }
}

export function getPeerVisual(
  state: LiveRoomState,
  peerIDs: string[],
  participantID: string,
  name: string,
): { title: string; className: string } {
  const isConnected = peerIDs.includes(participantID) && state.dataPeers.includes(participantID)
  const isSending = state.incomingFiles.some((file) => file.fromID === participantID)
  const isReceiving = state.sentFiles.some(
    (file) => file.peerID === participantID && (file.status === 'sending' || file.status === 'verifying'),
  )
  if (!isConnected) {
    return { title: `${name} · Disconnected`, className: 'bg-muted text-muted-foreground opacity-45 grayscale' }
  }
  if (isSending) {
    return { title: `${name} · Sending`, className: 'bg-blue-500 text-white ring-2 ring-blue-400/50' }
  }
  if (isReceiving) {
    return { title: `${name} · Receiving`, className: 'bg-emerald-500 text-white ring-2 ring-emerald-400/50' }
  }
  return { title: `${name} · Connected`, className: 'bg-accent text-accent-foreground' }
}

export function buildRoomActivity(
  files: File[],
  state: LiveRoomState,
  canSend: boolean,
  peerLabel: (participantID: string) => string,
  retryFile: (fileID: string, peerID: string) => void,
): {
  notes: RoomNoteMessageData[]
  waitingFiles: File[]
  activityItems: RoomActivityItem[]
  hasRoomActivity: boolean
  hasInitialRoomContent: boolean
} {
  const sentNotes: RoomNoteMessageData[] = files
    .filter((file) => isRoomNote(file.name))
    .map((file, index) => {
      const delivery = state.sentFiles
        .filter((progress) => progress.name === file.name && progress.size === file.size)
        .map((progress) => ({
          id: progress.id,
          size: progress.size,
          bytes: progress.sentBytes,
          status: progress.status,
          onRetry: progress.status === 'failed' && canSend ? () => retryFile(progress.id, progress.peerID) : undefined,
        }))
      return {
        id: `sent:${file.name}:${file.lastModified}:${index}`,
        name: file.name,
        blob: file,
        direction: 'sent',
        createdAt: file.lastModified || noteTimestamp(file.name),
        delivery,
      }
    })
  const receivedNotes: RoomNoteMessageData[] = state.receivedFiles
    .filter((file) => isRoomNote(file.name))
    .map((file) => ({
      id: `received:${file.id}`,
      name: file.name,
      blob: file.blob,
      direction: 'received',
      createdAt: file.receivedAt ?? noteTimestamp(file.name),
    }))
  const notes = [...sentNotes, ...receivedNotes].sort(
    (left, right) => left.createdAt - right.createdAt || left.id.localeCompare(right.id),
  )
  const sentProgress: LiveFileProgress[] = state.sentFiles.filter((file) => !isRoomNote(file.name))
  const receivedFiles = state.receivedFiles.filter((file) => !isRoomNote(file.name))
  const hasRoomActivity =
    state.sentFiles.length > 0 || state.incomingFiles.length > 0 || state.receivedFiles.length > 0
  const waitingFiles = files.filter(
    (file) =>
      !isRoomNote(file.name) &&
      !sentProgress.some((progress) => progress.name === file.name && progress.size === file.size),
  )
  const hasInitialRoomContent = notes.length > 0 || waitingFiles.length > 0
  const activityItems: RoomActivityItem[] = [
    ...notes.map((note) => ({ id: note.id, createdAt: note.createdAt, kind: 'note' as const, note })),
    ...sentProgress.map((file) => ({
      id: `sent:${file.id}`,
      createdAt: file.startedAt,
      kind: 'transfer' as const,
      transfer: {
        id: file.id,
        name: file.name,
        direction: 'sent' as const,
        peerLabel: peerLabel(file.peerID),
        startedAt: file.startedAt,
        size: file.size,
        bytes: file.sentBytes,
        status: file.status,
        route: file.route,
        fallbackReason: file.fallbackReason,
        onRetry: file.status === 'failed' && canSend ? () => retryFile(file.id, file.peerID) : undefined,
      },
    })),
    ...state.incomingFiles.map((file: IncomingFileProgress) => ({
      id: `incoming:${file.id}`,
      createdAt: file.startedAt,
      kind: 'transfer' as const,
      transfer: {
        id: file.id,
        name: isRoomNote(file.name) ? 'Note' : file.name,
        direction: 'received' as const,
        peerLabel: peerLabel(file.fromID),
        startedAt: file.startedAt,
        size: file.size,
        bytes: file.receivedBytes,
        status: file.status,
        route: file.route,
      },
    })),
    ...receivedFiles.map((file) => ({
      id: `received:${file.id}`,
      createdAt: file.receivedAt ?? 0,
      kind: 'received' as const,
      file,
      peerLabel: peerLabel(file.fromID),
    })),
    ...waitingFiles.map((file, index) => ({
      id: `queued:${file.name}:${file.lastModified}:${index}`,
      createdAt: file.lastModified,
      kind: 'transfer' as const,
      transfer: {
        id: `queued:${file.name}:${file.lastModified}:${index}`,
        name: file.name,
        direction: 'sent' as const,
        peerLabel: 'room',
        size: file.size,
        bytes: 0,
        status: 'queued' as const,
      },
    })),
  ].sort((left, right) => left.createdAt - right.createdAt || left.id.localeCompare(right.id))

  return { notes, waitingFiles, activityItems, hasRoomActivity, hasInitialRoomContent }
}
