'use client'

import { useEffect, useRef, useState } from 'react'
import { Clock3 } from 'lucide-react'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'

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
    let active = true
    let timer = 0
    async function poll() {
      try {
        const result = await api.getRoomJoinStatus(request.id, statusToken)
        if (!active) return
        if (result.request.status === 'approved') {
          onApprovedRef.current(result.request)
          return
        }
        if (result.request.status === 'rejected' || result.request.status === 'expired') {
          onRejectedRef.current(
            result.request.status === 'rejected' ? 'Your join request was rejected.' : 'Your join request expired.',
          )
          return
        }
        timer = window.setTimeout(() => void poll(), 1500)
      } catch (caught) {
        if (!active) return
        if (caught instanceof ApiError && ['join_not_found', 'room_unavailable', 'room_expired', 'forbidden'].includes(caught.code)) {
          onRejectedRef.current('This room is no longer available.')
          return
        }
        setError('Could not check room approval. Reconnecting…')
        timer = window.setTimeout(() => void poll(), 2500)
      }
    }
    void poll()
    return () => {
      active = false
      window.clearTimeout(timer)
    }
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
