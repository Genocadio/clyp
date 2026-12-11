'use client'

import { useState } from 'react'
import { LockOpen, RotateCcw } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ShareStatusBadge } from '@/components/ui/status-badge'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'
import type { RecipientSession, ResolveResult } from '@/lib/api/types'
import { PIN_PATTERN } from '@/lib/validation'

interface ApprovalGateProps {
  code: string
  resolution: ResolveResult
  onClaimed: (session: RecipientSession) => void
  onUseDifferentCode: () => void
}

export function ApprovalGate({ code, resolution, onClaimed, onUseDifferentCode }: ApprovalGateProps) {
  const { api } = useApi()
  const [pin, setPin] = useState('')
  const [pinError, setPinError] = useState<string | null>(null)
  const [claimError, setClaimError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)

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

      <div className="flex flex-col items-center gap-3">
        <ShareStatusBadge status={resolution.share.status} />
        <p className="text-sm text-muted-foreground">
          {resolution.requires_pin ? 'Enter the PIN to open this share.' : 'Ready to open.'}
        </p>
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
            onKeyDown={(event) => {
              if (event.key === 'Enter') {
                event.preventDefault()
                handleOpen()
              }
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
            disabled={busy || (resolution.requires_pin && pin.length < 4)}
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
