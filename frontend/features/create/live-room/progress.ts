// Extracted from use-live-room.ts; behavior unchanged.
import type { Dispatch, SetStateAction } from 'react'
import type { IncomingFileProgress, LiveFileProgress, LiveRoomState } from './types'

export function updateProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  id: string,
  update: Partial<LiveFileProgress>,
): void {
  setState((current) => ({
    ...current,
    // Never move the bar backwards: a retry can resume from a slightly lower confirmed offset.
    sentFiles: current.sentFiles.map((file) => {
      if (file.id !== id) return file
      const next = { ...file, ...update }
      if (typeof update.sentBytes === 'number' && update.sentBytes < file.sentBytes) {
        next.sentBytes = file.sentBytes
      }
      return next
    }),
  }))
}

export function updateIncomingProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  id: string,
  update: Partial<IncomingFileProgress>,
): void {
  setState((current) => ({
    ...current,
    incomingFiles: current.incomingFiles.map((file) => (file.id === id ? { ...file, ...update } : file)),
  }))
}

/** Inserts or refreshes an incoming entry so retries of the same file never render as duplicates. */
export function upsertIncomingProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  entry: IncomingFileProgress,
): void {
  setState((current) => {
    const existing = current.incomingFiles.find((file) => file.id === entry.id)
    if (!existing) return { ...current, incomingFiles: [...current.incomingFiles, entry] }
    return {
      ...current,
      incomingFiles: current.incomingFiles.map((file) =>
        file.id === entry.id
          ? {
              ...entry,
              startedAt: existing.startedAt,
              receivedBytes: Math.max(existing.receivedBytes, entry.receivedBytes),
            }
          : file,
      ),
    }
  })
}

export function removeIncomingProgress(setState: Dispatch<SetStateAction<LiveRoomState>>, id: string): void {
  setState((current) => ({
    ...current,
    incomingFiles: current.incomingFiles.filter((file) => file.id !== id),
  }))
}
