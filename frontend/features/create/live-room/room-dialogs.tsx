'use client'

import { useEffect, useId, useRef, useState } from 'react'
import { Check, Copy, Download, Maximize2, Minimize2, Send, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { TextField } from '@/components/ui/field'
import { NoteEditor } from '@/components/ui/note-editor'
import { QrCode } from '@/components/ui/qr-code'
import { canUseShareE2ee } from '@/lib/share-e2ee'
import { LIFETIME_OPTIONS, PIN_PATTERN } from '@/lib/validation'
import { downloadBlobFile } from './room-activity-helpers'

export interface ConvertToLinkOptions {
  lifetimeSeconds: number
  pin: string
  encryptLink?: boolean
}

interface RoomNoteOverlayProps {
  formId: string
  noteText: string
  setNoteText: (value: string) => void
  noteFileName: string | null
  noteReadOnly: boolean
  noteMaximized: boolean
  setNoteMaximized: (updater: (current: boolean) => boolean) => void
  canSend: boolean
  disabled: boolean
  onClose: () => void
  onSend: () => void
  onToast: (message: string) => void
}

export function RoomNoteOverlay({
  formId,
  noteText,
  setNoteText,
  noteFileName,
  noteReadOnly,
  noteMaximized,
  setNoteMaximized,
  canSend,
  disabled,
  onClose,
  onSend,
  onToast,
}: RoomNoteOverlayProps) {
  const [noteCopied, setNoteCopied] = useState(false)

  return (
    <form
      id={formId}
      className={`flex min-h-0 flex-col ${noteMaximized ? 'absolute inset-0 z-30' : ''}`}
      onSubmit={(event) => {
        event.preventDefault()
        if (!noteReadOnly) onSend()
      }}
    >
      <h3 className="sr-only">{noteReadOnly ? 'Shared note' : 'New note'}</h3>
      <label htmlFor={`${formId}-text`} className="sr-only">
        Note for connected peers
      </label>
      <NoteEditor
        id={`${formId}-text`}
        ariaLabel={noteReadOnly ? 'Shared note' : 'Note for connected peers'}
        value={noteText}
        onChange={setNoteText}
        readOnly={noteReadOnly}
        onPasteBlocked={() => onToast('Clipboard access was blocked. Paste into the note directly.')}
        className="flex-1 bg-background"
        windowControls={
          <>
            <button
              type="button"
              aria-label="Close note"
              title="Close"
              onClick={onClose}
              className="group grid size-3.5 place-items-center rounded-full bg-destructive/85 text-destructive-foreground transition-transform hover:scale-110 hover:bg-destructive focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <X className="size-2.5 opacity-0 transition-opacity group-hover:opacity-100" aria-hidden />
            </button>
            <button
              type="button"
              aria-label={noteMaximized ? 'Minimize note editor' : 'Maximize note editor'}
              title={noteMaximized ? 'Minimize' : 'Maximize'}
              onClick={() => setNoteMaximized((current) => !current)}
              className="group grid size-3.5 place-items-center rounded-full bg-emerald-500/85 text-white transition-transform hover:scale-110 hover:bg-emerald-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              {noteMaximized ? (
                <Minimize2 className="size-2 opacity-0 transition-opacity group-hover:opacity-100" aria-hidden />
              ) : (
                <Maximize2 className="size-2 opacity-0 transition-opacity group-hover:opacity-100" aria-hidden />
              )}
            </button>
          </>
        }
        bottomRightActions={
          <>
            {noteText.trim() ? (
              <>
                <button
                  type="button"
                  aria-label={noteCopied ? 'Note copied' : 'Copy note'}
                  title={noteCopied ? 'Copied' : 'Copy note'}
                  onClick={() => {
                    void navigator.clipboard
                      .writeText(noteText)
                      .then(() => {
                        setNoteCopied(true)
                        window.setTimeout(() => setNoteCopied(false), 1800)
                      })
                      .catch(() => onToast('Clipboard access failed.'))
                  }}
                  className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input"
                >
                  {noteCopied ? <Check className="size-4 text-success" aria-hidden /> : <Copy className="size-4" aria-hidden />}
                </button>
                <button
                  type="button"
                  aria-label="Download note"
                  title="Download note"
                  onClick={() => {
                    const filename =
                      noteFileName || `note-${new Date().toISOString().slice(0, 16).replace(/[:T]/g, '-')}.txt`
                    downloadBlobFile(filename, new Blob([noteText], { type: 'text/plain;charset=utf-8' }))
                  }}
                  className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input"
                >
                  <Download className="size-4" aria-hidden />
                </button>
              </>
            ) : null}
            {!noteReadOnly ? (
              <Button
                type="submit"
                size="icon"
                aria-label="Send note"
                title={canSend ? 'Send note' : 'Reconnect to send this note'}
                disabled={!noteText.trim() || !canSend || disabled}
                className="size-9 rounded-full shadow-md"
              >
                <Send className="size-4" aria-hidden />
              </Button>
            ) : null}
          </>
        }
      />
    </form>
  )
}

export function RoomQrDialog({
  open,
  roomCode,
  qrValue,
  onClose,
}: {
  open: boolean
  roomCode: string
  qrValue: string
  onClose: () => void
}) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const titleID = useId()

  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return
    if (open && !dialog.open) dialog.showModal()
    if (!open && dialog.open) dialog.close()
  }, [open])

  return (
    <dialog
      ref={dialogRef}
      aria-labelledby={titleID}
      onCancel={(event) => {
        event.preventDefault()
        onClose()
      }}
      onClose={onClose}
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose()
      }}
      className="m-auto w-[calc(100%-2rem)] max-w-sm rounded-3xl border border-border bg-surface p-0 text-foreground shadow-xl backdrop:bg-foreground/50"
    >
      <div className="flex flex-col items-center gap-4 p-6 text-center">
        <h2 id={titleID} className="text-lg font-semibold">
          Scan to join this room
        </h2>
        {qrValue ? <QrCode value={qrValue} alt={`QR code to join room ${roomCode}`} size={240} /> : null}
        <p className="text-sm text-muted-foreground">Point another device’s camera at this code to connect.</p>
        <Button type="button" variant="outline" autoFocus onClick={onClose}>
          Close
        </Button>
      </div>
    </dialog>
  )
}

export function ConvertToLinkDialog({
  open,
  pinRequired,
  busy,
  onConfirm,
  onClose,
}: {
  open: boolean
  pinRequired: boolean
  busy: boolean
  onConfirm: (options: ConvertToLinkOptions) => Promise<void>
  onClose: () => void
}) {
  const [lifetimeSeconds, setLifetimeSeconds] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [protectLink, setProtectLink] = useState(pinRequired)
  const [pin, setPin] = useState('')
  const [encryptLink, setEncryptLink] = useState(false)
  const [error, setError] = useState('')

  async function submit() {
    if (protectLink && !PIN_PATTERN.test(pin)) {
      setError('Enter a 4 to 8 digit PIN for the share link.')
      return
    }
    setError('')
    await onConfirm({
      lifetimeSeconds,
      pin: protectLink ? pin : '',
      encryptLink,
    })
  }

  return (
    <ConfirmDialog
      open={open}
      title="Create a share link?"
      confirmLabel="Create share link"
      busy={busy}
      onConfirm={() => void submit()}
      onClose={() => {
        if (!busy) {
          setError('')
          onClose()
        }
      }}
    >
      <div className="flex flex-col gap-4">
        <p>
          The direct room ends, then the sender’s files upload to a new share link. Local copies stay available until
          those uploads finish.
          {pinRequired ? ' Re-enter the room PIN to keep the share protected.' : ''}
        </p>
        <div role="radiogroup" aria-label="Share link lifetime" className="grid grid-cols-3 gap-2">
          {LIFETIME_OPTIONS.map((option) => (
            <button
              key={option.seconds}
              type="button"
              role="radio"
              aria-checked={lifetimeSeconds === option.seconds}
              onClick={() => setLifetimeSeconds(option.seconds)}
              className={`h-10 rounded-xl bg-background text-xs font-semibold ${
                lifetimeSeconds === option.seconds ? 'neu-pressed text-primary' : 'neu-raised text-foreground'
              }`}
            >
              {option.label}
            </button>
          ))}
        </div>
        <label className="flex items-center gap-2 text-sm text-foreground">
          <input
            type="checkbox"
            checked={protectLink}
            disabled={pinRequired}
            onChange={(event) => setProtectLink(event.currentTarget.checked)}
          />
          {pinRequired ? 'Keep the room PIN protection' : 'Protect link with a PIN'}
        </label>
        {protectLink ? (
          <TextField
            id="conversion-pin"
            label="Share PIN"
            inputMode="numeric"
            autoComplete="off"
            maxLength={8}
            value={pin}
            onChange={(event) => setPin(event.currentTarget.value.replace(/\D/g, ''))}
            error={error || undefined}
          />
        ) : null}
        {canUseShareE2ee() ? (
          <label className="flex items-center gap-2 text-sm text-foreground">
            <input
              type="checkbox"
              checked={encryptLink}
              onChange={(event) => setEncryptLink(event.currentTarget.checked)}
            />
            Encrypt link end-to-end (key stays in the link&apos;s #k= fragment)
          </label>
        ) : null}
      </div>
    </ConfirmDialog>
  )
}
