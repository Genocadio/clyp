'use client'

import { useEffect, useState } from 'react'
import { Check, ChevronDown, Copy, Download } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { NoteContentView } from '@/components/ui/note-content-view'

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
  senderLabel?: string
  onOpenInEditor?: (text: string, name: string) => void
  onDownload?: (name: string, blob: Blob) => void
  onError: (message: string) => void
}

function isShortNote(text: string | null): boolean {
  if (!text) return true
  const normalized = text.replace(/\r\n?/g, '\n').trim()
  if (normalized.includes('```')) return false
  return normalized.length <= 220 && normalized.split('\n').length <= 3
}

export function RoomNoteMessage({ note, senderLabel, onOpenInEditor, onDownload, onError }: RoomNoteMessageProps) {
  const [expanded, setExpanded] = useState(false)
  const [text, setText] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const shortNote = isShortNote(text)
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
          aria-label={shortNote ? `${expanded ? 'Collapse' : 'Expand'} note ${note.name}` : `Open note ${note.name}`}
          title={shortNote ? (expanded ? 'Collapse' : 'Expand') : 'Click to view full note'}
          className="flex min-w-0 flex-1 items-center gap-1.5 rounded-xl p-1.5 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={() => {
            if (!shortNote && onOpenInEditor && text !== null) {
              onOpenInEditor(text, note.name)
            } else {
              setExpanded((current) => !current)
            }
          }}
        >
          <span className="shrink-0 rounded-full bg-accent px-1.5 py-0.5 text-[0.6rem] font-semibold text-accent-foreground">
            {note.direction === 'sent' ? 'You' : (senderLabel || 'Peer')}
          </span>
          <span
            className="min-w-0 flex-1 line-clamp-2 whitespace-pre-line break-words text-left text-xs leading-4"
            title={preview}
          >
            {preview}
          </span>
        </button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={`${expanded ? 'Collapse' : 'Expand'} note ${note.name}`}
          aria-expanded={expanded}
          title={expanded ? 'Collapse' : 'Expand'}
          onClick={() => setExpanded((current) => !current)}
        >
          <ChevronDown className={`size-4 shrink-0 transition-transform ${expanded ? 'rotate-180' : ''}`} aria-hidden />
        </Button>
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
        {onDownload ? (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={`Download ${note.name}`}
            title="Download note"
            onClick={() => onDownload(note.name, note.blob)}
          >
            <Download className="size-4" aria-hidden />
          </Button>
        ) : null}
        </div>
        {expanded ? (
          <div
            aria-label={`Selectable text from ${note.name}`}
            className="mx-1.5 mb-1.5 max-h-56 select-text overflow-y-auto rounded-lg bg-muted/60 p-2.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
          >
            <NoteContentView text={text ?? ''} />
          </div>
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
