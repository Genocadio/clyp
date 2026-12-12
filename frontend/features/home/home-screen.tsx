'use client'

import { useEffect, useState } from 'react'
import { ArrowDownToLine, ArrowUpFromLine, Check, Laptop, Smartphone, Tablet, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { SegmentedTabs } from '@/components/ui/segmented-tabs'
import { ReceiveFlow } from '@/features/access/receive-flow'
import { CreateShareFlow } from '@/features/create/create-share-flow'
import { useNearby } from '@/lib/nearby/nearby-context'
import { useSessionUi } from '@/lib/session/session-ui-context'

type Mode = 'send' | 'receive'

const MODES = [
  { value: 'send', label: 'Send', icon: <ArrowUpFromLine className="size-5" aria-hidden /> },
  { value: 'receive', label: 'Receive', icon: <ArrowDownToLine className="size-5" aria-hidden /> },
] as const

function DeviceIcon({ type }: { type: 'phone' | 'tablet' | 'desktop' }) {
  if (type === 'phone') return <Smartphone className="size-4" aria-hidden />
  if (type === 'tablet') return <Tablet className="size-4" aria-hidden />
  return <Laptop className="size-4" aria-hidden />
}

/* Both panels stay mounted so an in-progress send or receive survives switching modes. */
export function HomeScreen() {
  const [mode, setMode] = useState<Mode>('send')
  const { activeMode, hasComposeContent } = useSessionUi()
  const { incomingInvite, acceptedInviteCode, notice, acceptInvite, declineInvite, clearNotice } = useNearby()

  useEffect(() => {
    if (activeMode) setMode(activeMode)
  }, [activeMode])

  useEffect(() => {
    if (acceptedInviteCode) setMode('receive')
  }, [acceptedInviteCode])

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 md:gap-6">
      {incomingInvite ? (
        <div className="pointer-events-none fixed inset-x-0 top-4 z-[100] flex justify-center px-4">
          <div
            role="alert"
            aria-live="assertive"
            className="pointer-events-auto flex w-fit max-w-[calc(100vw-2rem)] animate-rise flex-col items-center justify-center gap-3 rounded-2xl border border-primary/30 bg-surface px-5 py-3.5 text-center text-sm text-foreground shadow-xl"
          >
            <div className="flex items-center justify-center gap-2.5">
              <span className="grid size-8 shrink-0 place-items-center rounded-full bg-primary/15 text-primary">
                <DeviceIcon type={incomingInvite.fromDeviceType} />
              </span>
              <p className="leading-snug">
                <strong className="font-semibold">{incomingInvite.fromName}</strong>{' '}
                {incomingInvite.mode === 'quick_send'
                  ? incomingInvite.fileCount > 1
                    ? `wants to send ${incomingInvite.fileCount} files`
                    : 'wants to send a file'
                  : 'wants to start a live session'}
              </p>
            </div>
            <div className="flex items-center justify-center gap-2.5">
              <Button type="button" size="sm" onClick={acceptInvite}>
                <Check className="mr-1 size-4" aria-hidden />
                Accept
              </Button>
              <Button type="button" size="sm" variant="outline" onClick={declineInvite}>
                <X className="mr-1 size-4" aria-hidden />
                Decline
              </Button>
            </div>
          </div>
        </div>
      ) : notice ? (
        <div className="pointer-events-none fixed inset-x-0 top-4 z-[100] flex justify-center px-4">
          <div
            role="status"
            aria-live="polite"
            className="pointer-events-auto flex max-w-md animate-rise items-center gap-3 rounded-2xl border border-border bg-surface px-4 py-2.5 text-sm text-foreground shadow-xl"
          >
            <span className="min-w-0 flex-1">{notice}</span>
            <button
              type="button"
              aria-label="Dismiss notification"
              className="grid size-7 shrink-0 place-items-center rounded-full hover:bg-muted"
              onClick={clearNotice}
            >
              <X className="size-4" aria-hidden />
            </button>
          </div>
        </div>
      ) : null}
      <div
        id="mode-panel-send"
        role="tabpanel"
        aria-labelledby="mode-send"
        hidden={mode !== 'send'}
        className="flex min-h-0 flex-1 flex-col"
      >
        <CreateShareFlow />
      </div>
      <div
        id="mode-panel-receive"
        role="tabpanel"
        aria-labelledby="mode-receive"
        hidden={mode !== 'receive'}
        className="flex min-h-0 flex-1 flex-col"
      >
        <ReceiveFlow />
      </div>
      {!activeMode && !hasComposeContent ? (
        <div className="flex shrink-0 justify-center">
          <SegmentedTabs
            idPrefix="mode"
            label="Send or receive"
            options={MODES}
            value={mode}
            onChange={setMode}
            className="shadow-lg shadow-black/30"
          />
        </div>
      ) : null}
    </div>
  )
}
