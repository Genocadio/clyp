'use client'

import { useEffect, useId, useRef, type ReactNode } from 'react'
import { Button } from '@/components/ui/button'

interface ConfirmDialogProps {
  open: boolean
  title: string
  children: ReactNode
  confirmLabel: string
  destructive?: boolean
  busy?: boolean
  onConfirm: () => void
  onClose: () => void
}

/**
 * Native modal dialog: the browser provides focus trapping, Escape handling, and
 * focus return to the trigger. Cancel comes first so it receives initial focus.
 */
export function ConfirmDialog({
  open,
  title,
  children,
  confirmLabel,
  destructive = false,
  busy = false,
  onConfirm,
  onClose,
}: ConfirmDialogProps) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const titleId = useId()

  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return
    if (open && !dialog.open) dialog.showModal()
    if (!open && dialog.open) dialog.close()
  }, [open])

  return (
    <dialog
      ref={dialogRef}
      aria-labelledby={titleId}
      onCancel={(event) => {
        event.preventDefault()
        if (!busy) onClose()
      }}
      className="m-auto w-[calc(100%-2rem)] max-w-md rounded-xl border border-border bg-surface p-0 text-foreground shadow-xl backdrop:bg-foreground/40"
    >
      <div className="flex flex-col gap-4 p-6">
        <h2 id={titleId} className="text-lg font-semibold tracking-tight">
          {title}
        </h2>
        <div className="text-sm leading-relaxed text-muted-foreground">{children}</div>
        <div className="flex flex-col gap-3 sm:flex-row sm:justify-end">
          <Button variant="outline" size="lg" className="h-11 px-4" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button
            size="lg"
            className={
              destructive
                ? 'h-11 bg-destructive px-4 text-white hover:bg-destructive/90'
                : 'h-11 px-4'
            }
            onClick={onConfirm}
            disabled={busy}
          >
            {busy ? 'Working…' : confirmLabel}
          </Button>
        </div>
      </div>
    </dialog>
  )
}
