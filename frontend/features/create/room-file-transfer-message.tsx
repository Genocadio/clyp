'use client'

import { useState } from 'react'
import { FileText, RotateCcw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { formatBytes, formatEta, formatSpeed, shortenFileName } from '@/lib/format'

export interface RoomFileTransferMessageData {
  id: string
  name: string
  direction: 'sent' | 'received'
  peerLabel: string
  startedAt?: number
  size: number
  bytes: number
  status: 'queued' | 'sending' | 'receiving' | 'verifying' | 'sent' | 'failed'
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
  const isActive = transfer.status === 'sending' || transfer.status === 'receiving'
  // Average speed since the start stays steady, unlike a per-tick rate that jumps.
  const elapsedSeconds = startedAt ? (Date.now() - startedAt) / 1000 : 0
  const speed = isActive && elapsedSeconds >= 1 && transfer.bytes > 0 ? transfer.bytes / elapsedSeconds : 0
  const remainingSeconds = speed > 0 ? Math.max(0, transfer.size - transfer.bytes) / speed : 0
  const rateText = speed > 0 ? ` · ${formatSpeed(speed)} · ${formatEta(remainingSeconds)} left` : ''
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
          <span>{formatBytes(progressValue)} / {formatBytes(transfer.size)}{rateText}</span>
        </div>
        <progress
          className="mt-1 block h-1 w-full accent-primary"
          value={progressValue}
          max={Math.max(transfer.size, 1)}
          aria-label={`${isSent ? 'Sending' : 'Receiving'} ${transfer.name} ${isSent ? 'to' : 'from'} ${transfer.peerLabel}`}
        />
      </article>
    </li>
  )
}
