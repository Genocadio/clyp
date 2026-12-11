'use client'

import { useEffect, useState } from 'react'
import { Check, ChevronDown, Copy } from 'lucide-react'
import { Button } from '@/components/ui/button'

export interface RoomNoteMessageData {
  id: string
  name: string
  blob: Blob
  direction: 'sent' | 'received'
  createdAt: number
  delivery?: Array<{
    id: string
    size: number
    bytes: number
    status: 'sending' | 'verifying' | 'sent' | 'failed'
    onRetry?: () => void
  }>
}

interface RoomNoteMessageProps {
  note: RoomNoteMessageData
  onError: (message: string) => void
}

export function RoomNoteMessage({ note, onError }: RoomNoteMessageProps) {
  const [expanded, setExpanded] = useState(false)
  const [text, setText] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const preview = text?.split(/\r?\n/).filter((line) => line.trim()).slice(0, 2).join('\n') ?? ''
  const delivery = note.delivery ?? []
  const failedDeliveries = delivery.filter((item) => item.status === 'failed')
  const deliveryStatus = failedDeliveries.length > 0
    ? 'failed'
    : delivery.some((item) => item.status === 'sending')
      ? 'sending'
      : delivery.some((item) => item.status === 'verifying')
        ? 'verifying'
        : 'sent'
  const deliveredBytes = delivery.reduce(
    (total, item) => total + (item.status === 'sent' || item.status === 'verifying' ? item.size : item.bytes),
    0,
  )
  const deliverySize = delivery.reduce((total, item) => total + item.size, 0)

  useEffect(() => {
    let active = true
    setText(null)
    void note.blob.text()
      .then((value) => {
        if (active) setText(value)
      })
      .catch((error: unknown) => {
        if (active) {
          setText('')
          onError(error instanceof Error ? error.message : 'Could not read this note.')
        }
      })
    return () => {
      active = false
    }
  }, [note.blob, onError])

  async function copyNote() {
    if (text === null) return
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
    } catch (error) {
      onError(error instanceof Error ? error.message : 'Clipboard access failed. Select the note text to copy it.')
    }
  }

  return (
    <li className={`flex w-full ${note.direction === 'sent' ? 'justify-end' : 'justify-start'}`}>
      <article className={`w-fit max-w-[86%] min-w-0 rounded-2xl p-1 ${note.direction === 'sent' ? 'bg-primary/10' : 'bg-surface'}`}>
        <div className="flex items-center gap-1">
        <button
          type="button"
          aria-label={`${expanded ? 'Collapse' : 'Expand'} note ${note.name}`}
          aria-expanded={expanded}
          className="flex min-w-0 flex-1 items-center gap-1.5 rounded-xl p-1.5 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={() => setExpanded((current) => !current)}
        >
          <span           className="shrink-0 rounded-full bg-accent px-1.5 py-0.5 text-[0.6rem] font-semibold text-accent-foreground">
            {note.direction === 'sent' ? 'You' : 'Peer'}
          </span>
          <span
            className="min-w-0 flex-1 line-clamp-2 whitespace-pre-line break-words text-left text-xs leading-4"
            title={preview}
          >
            {preview}
          </span>
          <ChevronDown className={`size-4 shrink-0 transition-transform ${expanded ? 'rotate-180' : ''}`} aria-hidden />
        </button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={copied ? `Copied ${note.name}` : `Copy ${note.name}`}
          title={copied ? 'Copied' : 'Copy note'}
          disabled={text === null}
          onClick={() => void copyNote()}
        >
          {copied ? <Check className="size-4 text-success" aria-hidden /> : <Copy className="size-4" aria-hidden />}
        </Button>
        </div>
        {expanded ? (
          <pre
            aria-label={`Selectable text from ${note.name}`}
            className="mx-1.5 mb-1.5 max-h-32 select-text overflow-y-auto rounded-lg bg-muted p-2 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap text-foreground [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
          >
            <code>{text ?? ''}</code>
          </pre>
        ) : null}
        {delivery.length > 0 ? (
          <div className="px-2 pb-1.5">
            <div className="flex items-center justify-between gap-2 text-[0.65rem] text-muted-foreground">
              <span>
                {deliveryStatus === 'sent'
                  ? `Sent to ${delivery.length} peer${delivery.length === 1 ? '' : 's'}`
                  : `Sending to ${delivery.length} peer${delivery.length === 1 ? '' : 's'} · ${deliveryStatus}`}
              </span>
              {failedDeliveries.length > 0 ? (
                <button
                  type="button"
                  className="underline underline-offset-2"
                  onClick={() => failedDeliveries.forEach((item) => item.onRetry?.())}
                >
                  Retry
                </button>
              ) : null}
            </div>
            {deliveryStatus !== 'sent' ? (
              <progress
                className="mt-1 h-1 w-full accent-primary"
                value={deliveredBytes}
                max={Math.max(deliverySize, 1)}
                aria-label="Sending note to peers"
              />
            ) : null}
          </div>
        ) : null}
      </article>
    </li>
  )
}
