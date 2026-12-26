// Extracted from use-live-room.ts; behavior unchanged.
import { ApiError } from '@/lib/api/client'

export class RoomRejoinUnavailableError extends Error {
  constructor() {
    super('This room can no longer be rejoined.')
    this.name = 'RoomRejoinUnavailableError'
  }
}

export function isRoomUnavailableError(error: unknown): boolean {
  return error instanceof RoomRejoinUnavailableError ||
    (error instanceof ApiError && ['forbidden', 'join_not_found', 'room_expired', 'room_unavailable'].includes(error.code))
}
