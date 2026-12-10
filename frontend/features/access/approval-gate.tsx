'use client'

import { useRef, useState } from 'react'
import useSWR from 'swr'
import { CheckCircle2, Clock, LockOpen, RotateCcw, Send, XCircle } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ShareStatusBadge } from '@/components/ui/status-badge'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'
import type { AccessRequest, RecipientSession, ResolveResult } from '@/lib/api/types'
import { PIN_PATTERN } from '@/lib/validation'

type PendingRequest = AccessRequest & { status_token: string }

const POLL_BASE_MS = 3000
const POLL_MAX_MS = 30_000

interface ApprovalGateProps {
  code: string
  resolution: ResolveResult
  onClaimed: (session: RecipientSession) => void
  onUseDifferentCode: () => void
}

function ApprovalIndicator({
  status,
  onRequest,
  busy,
}: {
  status: AccessRequest['status'] | undefined
  onRequest: () => void
  busy: boolean
}) {
  if (status === 'approved') {
    return (
      <span role="status" aria-label="Approved" title="Approved" className="grid size-20 animate-pop place-items-center rounded-full bg-success/15 text-success">
        <CheckCircle2 className="size-9" aria-hidden />
      </span>
    )
  }
  if (status === 'pending') {
    return (
      <span role="status" aria-label="Waiting for approval" title="Waiting" className="grid size-20 animate-pulse place-items-center rounded-full bg-warning/15 text-warning">
        <Clock className="size-9" aria-hidden />
      </span>
    )
  }
  return (
    <div className="flex flex-col items-center gap-3">
      {status === 'rejected' ? <XCircle className="size-6 text-destructive" aria-label="Declined" /> : null}
      <Button
        type="button"
        size="icon-lg"
        className="size-20 rounded-full"
        onClick={onRequest}
        disabled={busy}
        aria-label="Request access"
        title="Request access"
      >
        <Send className="size-8" aria-hidden />
      </Button>
    </div>
  )
}

export function ApprovalGate({ code, resolution, onClaimed, onUseDifferentCode }: ApprovalGateProps) {
  const { api } = useApi()
  const [pin, setPin] = useState('')
  const [pinError, setPinError] = useState<string | null>(null)
  const [request, setRequest] = useState<PendingRequest | null>(null)
  const [requestError, setRequestError] = useState<unknown>(null)
  const [claimError, setClaimError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const pollCount = useRef(0)

  /* Polling backs off exponentially and stops once the sender decides or the request expires. */
  const statusKey = request ? (['access-request-status', request.id, request.status_token] as const) : null
  const { data: statusData, error: statusError } = useSWR(
    statusKey,
    ([, requestId, statusToken]) => api.getAccessRequestStatus(requestId, statusToken),
    {
      refreshInterval: (latest) => {
        if (!latest || latest.request.status !== 'pending') return 0
        const delay = Math.min(POLL_BASE_MS * 2 ** pollCount.current, POLL_MAX_MS)
        pollCount.current += 1
        return delay
      },
      shouldRetryOnError: false,
      revalidateOnFocus: true,
    },
  )

  const requestStatus = statusData?.request.status ?? request?.status
  const approvalNeeded = resolution.requires_approval
  const claimBlocked = busy || (approvalNeeded && requestStatus !== 'approved')

  async function requestAccess() {
    setBusy(true)
    setRequestError(null)
    try {
      const created = await api.requestAccess(code)
      pollCount.current = 0
      setRequest(created.request)
    } catch (error) {
      setRequestError(error)
    } finally {
      setBusy(false)
    }
  }

  async function claimAccess() {
    setBusy(true)
    setClaimError(null)
    try {
      const session = await api.claimAccess(code, resolution.requires_pin ? pin : undefined)
      onClaimed(session)
    } catch (error) {
      setClaimError(error)
      if (error instanceof ApiError && ['pin_invalid', 'invalid_pin'].includes(error.code)) setPin('')
    } finally {
      setBusy(false)
    }
  }

  function handleOpen() {
    if (resolution.requires_pin && !PIN_PATTERN.test(pin)) {
      setPinError('4 to 8 digits.')
      return
    }
    void claimAccess()
  }

  return (
    <section className="mx-auto flex min-h-0 w-full max-w-xl flex-1 flex-col items-center justify-center gap-8 rounded-3xl bg-background p-6 neu-raised sm:p-8">
      <h2 className="text-xl font-semibold text-foreground">Open share</h2>

      <div className="flex flex-col items-center gap-4">
        <ShareStatusBadge status={resolution.share.status} />
        {approvalNeeded ? (
          <ApprovalIndicator status={requestStatus} onRequest={() => void requestAccess()} busy={busy} />
        ) : null}
        {requestError || statusError ? <ErrorAlert error={requestError ?? statusError} /> : null}
      </div>

      <div className="flex w-full max-w-sm flex-col gap-4">
        {resolution.requires_pin ? (
          <input
            type="password"
            inputMode="numeric"
            autoComplete="off"
            maxLength={8}
            aria-label="PIN"
            placeholder="PIN"
            value={pin}
            onChange={(event) => {
              setPin(event.currentTarget.value.replace(/\D/g, ''))
              setPinError(null)
            }}
            aria-invalid={pinError ? true : undefined}
            aria-describedby={pinError ? 'access-pin-error' : undefined}
            className="h-14 rounded-2xl border border-input bg-background text-center font-mono text-2xl tracking-[0.4em] text-foreground outline-none neu-pressed placeholder:text-base placeholder:tracking-normal placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring aria-invalid:border-destructive"
          />
        ) : null}
        {pinError ? (
          <span id="access-pin-error" className="text-sm text-destructive">
            {pinError}
          </span>
        ) : null}
        {claimError ? <ErrorAlert error={claimError} /> : null}

        <div className="flex items-center gap-3">
          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            className="size-14 shrink-0 rounded-full"
            onClick={onUseDifferentCode}
            aria-label="Use another code"
            title="Use another code"
          >
            <RotateCcw className="size-5" aria-hidden />
          </Button>
          <Button
            type="button"
            size="lg"
            className="h-14 flex-1 rounded-2xl"
            disabled={claimBlocked}
            onClick={handleOpen}
            aria-label="Open share"
            title="Open share"
          >
            <LockOpen className="size-6" aria-hidden />
          </Button>
        </div>
      </div>
    </section>
  )
}
