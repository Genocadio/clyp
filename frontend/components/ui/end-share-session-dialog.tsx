'use client'

import { useEffect, useId, useRef } from 'react'
import { Download, LogOut, Trash2 } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'

interface EndShareSessionDialogProps {
  open: boolean
  recoveryGenerated: boolean
  busy: boolean
  error?: unknown
  onDownloadRecoveryAndEnd: () => void
  onLeaveActive: () => void
  onDeleteShare: () => void
  onClose: () => void
}

export function EndShareSessionDialog({
  open,
  recoveryGenerated,
  busy,
  error,
  onDownloadRecoveryAndEnd,
  onLeaveActive,
  onDeleteShare,
  onClose,
}: EndShareSessionDialogProps) {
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
      onClick={(event) => {
        if (event.target === dialogRef.current && !busy) onClose()
      }}
      className="m-auto overflow-visible rounded-3xl bg-background p-0 text-foreground shadow-2xl neu-raised backdrop:bg-background/50 backdrop:backdrop-blur-xs"
    >
      <div className="flex flex-col items-center gap-3 p-5">
        <h2 id={titleId} className="sr-only">
          End session
        </h2>
        {error ? (
          <div className="max-w-xs">
            <ErrorAlert error={error} />
          </div>
        ) : null}
        <div className="flex items-center justify-center gap-4">
          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            className="size-12 rounded-full text-primary"
            aria-label={recoveryGenerated ? 'Download recovery again and end session' : 'Download recovery and end session'}
            title={recoveryGenerated ? 'Download recovery again & end' : 'Download recovery & end'}
            disabled={busy}
            onClick={onDownloadRecoveryAndEnd}
          >
            <Download className="size-5" aria-hidden />
          </Button>

          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            className="size-12 rounded-full text-foreground"
            aria-label="Leave link active and end session"
            title={
              recoveryGenerated
                ? 'Leave link active & end session'
                : 'Leave link active & end session (auto-deletes in 20m if unused)'
            }
            disabled={busy}
            onClick={onLeaveActive}
          >
            <LogOut className="size-5" aria-hidden />
          </Button>

          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            className="size-12 rounded-full text-destructive hover:text-destructive"
            aria-label="Delete share and end session"
            title="Delete share & end session"
            disabled={busy}
            onClick={onDeleteShare}
          >
            <Trash2 className="size-5" aria-hidden />
          </Button>
        </div>
      </div>
    </dialog>
  )
}
