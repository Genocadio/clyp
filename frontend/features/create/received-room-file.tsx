'use client'

import { useEffect, useState } from 'react'
import { Check, Copy, Download, FileText, NotebookText } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { formatBytes, shortenFileName } from '@/lib/format'
import { MAX_TEXT_BYTES } from '@/lib/validation'
import type { ReceivedLiveFile } from './use-live-room'

interface ReceivedRoomFileProps {
  file: ReceivedLiveFile
  receivedAt?: number
  onDownload: (name: string, blob: Blob) => void
  onError: (message: string) => void
  senderLabel?: string
}

export function ReceivedRoomFile({ file, receivedAt, onDownload, onError, senderLabel = 'Peer' }: ReceivedRoomFileProps) {
  const isPlainText = file.blob.type.startsWith('text/plain')
  const canPreview = isPlainText && file.blob.size <= MAX_TEXT_BYTES
  const [text, setText] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const [nameExpanded, setNameExpanded] = useState(false)

  useEffect(() => {
    if (!canPreview) return
    let active = true
    setText(null)
    void file.blob.text()
      .then((value) => {
        if (active) setText(value)
      })
      .catch((error: unknown) => {
        if (active) {
          setText('')
          onError(error instanceof Error ? error.message : 'Could not read the received file.')
        }
      })
    return () => {
      active = false
    }
  }, [canPreview, file.blob, onError])

  async function copyText() {
    if (text === null) return
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
    } catch (error) {
      setCopied(false)
      onError(error instanceof Error ? error.message : 'Clipboard access failed. Select the text to copy it.')
    }
  }

  const Icon = isPlainText ? NotebookText : FileText
  const receivedDate = receivedAt ? new Date(receivedAt) : null
  const receivedTime = receivedDate
    ? new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' }).format(receivedDate)
    : null

  return (
    <li className="flex w-full justify-start">
      <article className="w-fit max-w-[86%] min-w-0 rounded-2xl bg-surface px-3 py-2 sm:max-w-sm">
        <div className="mb-1 flex items-center justify-between gap-3 text-[0.65rem] leading-4 text-muted-foreground">
          <span className="font-semibold">{senderLabel}</span>
          {receivedTime && receivedDate ? (
            <time dateTime={receivedDate.toISOString()} title={`Received at ${receivedDate.toLocaleString()}`}>
              Received {receivedTime}
            </time>
          ) : null}
        </div>
        <div className="flex min-w-0 items-center gap-2">
          <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-accent text-accent-foreground">
            <Icon className="size-4" aria-hidden />
          </span>
          <div className="min-w-0 flex-1">
            <button
              type="button"
              aria-label={`${nameExpanded ? 'Shorten' : 'Expand'} filename ${file.name}`}
              aria-expanded={nameExpanded}
              className={`block min-w-0 max-w-56 text-left text-xs font-medium leading-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${nameExpanded ? 'whitespace-normal [overflow-wrap:anywhere]' : 'truncate'}`}
              title={file.name}
              onClick={() => setNameExpanded((current) => !current)}
            >
              {nameExpanded ? file.name : shortenFileName(file.name)}
            </button>
            <p className="text-[0.65rem] text-muted-foreground">Received · {formatBytes(file.blob.size)}</p>
          </div>
          {canPreview ? (
            <Button
              type="button"
              variant="outline"
              size="icon-sm"
              aria-label={copied ? `Copied ${file.name}` : `Copy ${file.name}`}
              title={copied ? 'Copied' : 'Copy note text'}
              disabled={text === null}
              onClick={() => void copyText()}
            >
              {copied ? <Check className="size-3.5 text-success" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
            </Button>
          ) : null}
          <Button
            type="button"
            variant="outline"
            size="icon-sm"
            aria-label={`Download ${file.name}`}
            title={`Download ${file.name}`}
            onClick={() => onDownload(file.name, file.blob)}
          >
            <Download className="size-3.5" aria-hidden />
          </Button>
        </div>
        {canPreview ? (
          text === null ? (
            <span className="size-4 animate-spin self-center rounded-full border-2 border-current border-t-transparent" aria-label="Loading preview" />
          ) : (
            <pre aria-label={`Selectable text from ${file.name}`} className="mt-1 max-h-40 select-text overflow-auto rounded-lg bg-muted p-2 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap text-foreground [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
              <code>{text}</code>
            </pre>
          )
        ) : null}
      </article>
    </li>
  )
}
