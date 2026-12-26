'use client'

import { useEffect, useRef, useState } from 'react'
import { Clock3 } from 'lucide-react'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'
import { JoinWatchAborted, watchJoinRequest } from '@/lib/room-join-events'

const GONE_CODES = ['join_not_found', 'room_unavailable', 'room_expired', 'forbidden']

interface RoomApprovalWaitProps {
  api: ApiClient
  request: RoomJoinRequest
  statusToken: string
  onApproved: (request: RoomJoinRequest) => void
  onRejected: (reason: string) => void
  onCancel: () => void
}

export function RoomApprovalWait({ api, request, statusToken, onApproved, onRejected, onCancel }: RoomApprovalWaitProps) {
  const [error, setError] = useState('')
  const onApprovedRef = useRef(onApproved)
  onApprovedRef.current = onApproved
  const onRejectedRef = useRef(onRejected)
  onRejectedRef.current = onRejected

  useEffect(() => {
    // The server pushes the decision over a WebSocket; no polling.
    const controller = new AbortController()
    void watchJoinRequest({
      url: api.roomJoinEventsUrl(request.id),
      statusToken,
      signal: controller.signal,
      checkOnce: async () => {
        try {
          return (await api.getRoomJoinStatus(request.id, statusToken)).request
        } catch (caught) {
          if (caught instanceof ApiError && GONE_CODES.includes(caught.code)) throw new Error(caught.code)
          throw caught
        }
      },
      onConnectionProblem: (problem) => setError(problem ? 'Connection to the room was lost. Reconnecting…' : ''),
    }).then(
      (outcome) => {
        if (outcome.kind === 'approved') onApprovedRef.current(outcome.request)
        else if (outcome.kind === 'rejected') onRejectedRef.current('Your join request was rejected.')
        else if (outcome.kind === 'expired') onRejectedRef.current('Your join request expired.')
        else onRejectedRef.current('This room is no longer available.')
      },
      (caught: unknown) => {
        if (!(caught instanceof JoinWatchAborted)) setError('Could not check room approval. Reload to try again.')
      },
    )
    return () => controller.abort()
  }, [api, request.id, statusToken])

  return (
    <section className="mx-auto flex min-h-0 w-full max-w-xl flex-1 flex-col items-center justify-center gap-5 rounded-3xl bg-background p-6 neu-raised sm:p-8">
      <div className="grid size-20 place-items-center rounded-full bg-background text-primary neu-pressed">
        <Clock3 className="size-9 animate-pulse" aria-hidden />
      </div>
      <h2 className="text-xl font-semibold">Waiting for approval</h2>
      <p role="status" aria-live="polite" className="max-w-sm text-center text-sm text-muted-foreground">
        The sender or someone already in the room must approve your join request.
      </p>
      {error ? <Alert tone="danger" role="alert">{error}</Alert> : null}
      <Button type="button" variant="outline" className="neu-raised active:neu-pressed" onClick={onCancel}>Cancel</Button>
    </section>
  )
}
