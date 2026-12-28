'use client'

import { useState } from 'react'
import { FileText, RotateCcw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { formatBytes, formatEta, formatSpeed, shortenFileName } from '@/lib/format'
import { estimateRemainingSeconds } from '@/lib/transfer-rate'
import { useTransferRate } from '@/lib/use-transfer-rate'
import type { FallbackReason, TransferRoute } from './live-room/types'

const ROUTE_LABELS: Record<TransferRoute, string> = {
  lan: 'Direct · same network',
  p2p: 'Direct',
  turn: 'Via TURN relay',
  relay: 'Via Clyp relay',
}

/** Plain-language reason shown when a file could not go directly between the browsers. */
export const FALLBACK_REASON_TEXT: Record<FallbackReason, string> = {
  dc_timeout: 'A direct connection did not open in time. A firewall or network may be blocking it.',
  ice_failed: 'Your network blocks direct connections between these devices.',
  webrtc_unstable: 'The direct connection kept dropping, so this file switched to the relay.',
  turn_large_file: 'Large files go through the Clyp relay because it is faster than the TURN relay on this link.',
  no_direct_link: 'No direct connection was open, so this file went through the relay.',
}

export interface RoomFileTransferMessageData {
  id: string
  name: string
  direction: 'sent' | 'received'
  peerLabel: string
  startedAt?: number
  size: number
  bytes: number
  status: 'queued' | 'sending' | 'receiving' | 'verifying' | 'sent' | 'failed'
  route?: TransferRoute
  fallbackReason?: FallbackReason
  onRetry?: () => void
}

interface RoomFileTransferMessageProps {
  transfer: RoomFileTransferMessageData
}

export function RoomFileTransferMessage({ transfer }: RoomFileTransferMessageProps) {
  const [nameExpanded, setNameExpanded] = useState(false)
  const isSent = transfer.direction === 'sent'
  const startedAt = transfer.startedAt
  const startedDate = startedAt ? new Date(startedAt) : null
  const startTime = startedDate
    ? new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' }).format(startedDate)
    : null
  const progressValue = transfer.status === 'sent' || transfer.status === 'verifying'
    ? transfer.size
    : transfer.bytes
  const progressPercent = transfer.status === 'sent' || transfer.status === 'verifying'
    ? 100
    : transfer.size > 0
      ? progressValue >= transfer.size
        ? 100
        : Math.min(99, Math.floor((progressValue / transfer.size) * 100))
      : 0
  const isActive = transfer.status === 'sending' || transfer.status === 'receiving'
  // A rolling window ignores resumed bytes and old pauses, unlike an average since the start.
  const speed = useTransferRate(transfer.bytes, isActive)
  const remainingSeconds = isActive ? estimateRemainingSeconds(transfer.size, transfer.bytes, speed) : null
  const rateText = remainingSeconds !== null ? ` · ${formatSpeed(speed)} · ${formatEta(remainingSeconds)} left` : ''
  const routeLabel = transfer.route ? ROUTE_LABELS[transfer.route] : null
  const fallbackText = transfer.route === 'relay' && transfer.fallbackReason
    ? FALLBACK_REASON_TEXT[transfer.fallbackReason]
    : null
  const statusText = transfer.status === 'queued'
    ? 'Waiting to send'
    : transfer.status === 'sent'
      ? `Sent to ${transfer.peerLabel}`
      : transfer.status === 'failed'
        ? `Failed · ${isSent ? `to ${transfer.peerLabel}` : `from ${transfer.peerLabel}`}`
        : `${transfer.status === 'verifying' ? 'Verifying' : isSent ? 'Sending to' : 'Receiving from'} ${transfer.peerLabel}`

  return (
    <li className={`flex w-full ${isSent ? 'justify-end' : 'justify-start'}`}>
      <article className={`w-fit max-w-[86%] min-w-0 rounded-2xl px-3 py-2 sm:max-w-sm ${isSent ? 'bg-primary/10' : 'bg-surface'}`}>
        <div className="mb-1 flex items-center justify-between gap-3 text-[0.65rem] leading-4 text-muted-foreground">
          <span className="font-semibold">{isSent ? 'You' : transfer.peerLabel}</span>
          {startTime && startedDate ? (
            <time dateTime={startedDate.toISOString()} title={`Started at ${startedDate.toLocaleString()}`}>
              Started {startTime}
            </time>
          ) : null}
        </div>
        <div className="flex min-w-0 items-center gap-2">
          <FileText className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          <button
            type="button"
            aria-label={`${nameExpanded ? 'Shorten' : 'Expand'} filename ${transfer.name}`}
            aria-expanded={nameExpanded}
            className={`min-w-0 max-w-56 flex-1 text-left text-xs font-medium leading-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${nameExpanded ? 'whitespace-normal [overflow-wrap:anywhere]' : 'truncate'}`}
            title={transfer.name}
            onClick={() => setNameExpanded((current) => !current)}
          >
            {nameExpanded ? transfer.name : shortenFileName(transfer.name)}
          </button>
          <span className="shrink-0 text-[0.65rem] text-muted-foreground">{formatBytes(transfer.size)}</span>
          {transfer.onRetry ? (
            <Button
              type="button"
              size="icon-xs"
              variant="outline"
              aria-label={`Retry sending ${transfer.name}`}
              onClick={transfer.onRetry}
            >
              <RotateCcw className="size-3" aria-hidden />
            </Button>
          ) : null}
        </div>
        <div className="mt-1 flex items-center justify-between gap-3 text-[0.65rem] leading-4 text-muted-foreground">
          <span>{statusText}</span>
          <span className="tabular-nums">
            {isActive ? `${progressPercent}% · ` : ''}
            {formatBytes(progressValue)} / {formatBytes(transfer.size)}
            {rateText}
          </span>
        </div>
        {routeLabel ? (
          <p className="mt-1 text-[0.65rem] leading-4 text-muted-foreground" title={fallbackText ?? undefined}>
            {routeLabel}
            {fallbackText ? <span className="block">{fallbackText}</span> : null}
          </p>
        ) : null}
        <div
          role="progressbar"
          aria-valuenow={progressPercent}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-label={`${isSent ? 'Sending' : 'Receiving'} ${transfer.name} ${isSent ? 'to' : 'from'} ${transfer.peerLabel}`}
          className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-muted"
        >
          <div
            className="h-full rounded-full bg-primary transition-[width] duration-150 ease-out"
            style={{ width: `${progressPercent}%` }}
          />
        </div>
      </article>
    </li>
  )
}
