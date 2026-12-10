import { AlertCircle, CheckCircle2, Loader2, RotateCw, X } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { formatBytes, formatPercent } from '@/lib/format'
import type { UploadState } from './use-upload-queue'

interface UploadRowProps {
  name: string
  size: number
  offset: number
  state: UploadState
  error?: unknown
  onRetry?: () => void
  onAbort?: () => void
}

function StateIcon({ state }: { state: UploadState }) {
  if (state === 'completed') return <CheckCircle2 className="size-5 text-success" aria-label="Saved" />
  if (state === 'failed') return <AlertCircle className="size-5 text-destructive" aria-label="Paused" />
  if (state === 'uploading' || state === 'creating') return <Loader2 className="size-5 animate-spin text-primary" aria-label="Uploading" />
  return <span aria-hidden className="size-2.5 rounded-full bg-input" />
}

export function UploadRow({ name, size, offset, state, error, onRetry, onAbort }: UploadRowProps) {
  const percent = state === 'completed' ? 100 : formatPercent(offset, size)
  const canAbort = state === 'queued' || state === 'creating' || state === 'uploading' || state === 'failed'

  return (
    <li className="flex flex-col gap-3 rounded-2xl bg-surface p-4">
      <div className="flex items-center gap-3">
        <span className="grid size-6 shrink-0 place-items-center">
          <StateIcon state={state} />
        </span>
        <div className="min-w-0 flex-1">
          <p className="truncate text-sm font-medium text-foreground" title={name}>
            {name}
          </p>
          <p className="text-xs text-muted-foreground">{formatBytes(size)}</p>
        </div>
        {state === 'failed' && onRetry ? (
          <Button type="button" variant="outline" size="icon-lg" className="rounded-full" onClick={onRetry} aria-label={`Resume ${name}`} title="Resume">
            <RotateCw aria-hidden />
          </Button>
        ) : null}
        {canAbort && onAbort ? (
          <Button type="button" variant="ghost" size="icon-lg" className="rounded-full" onClick={onAbort} aria-label={`Remove ${name}`} title="Remove">
            <X aria-hidden />
          </Button>
        ) : null}
      </div>
      {state !== 'queued' && state !== 'aborted' ? (
        <div
          role="progressbar"
          aria-label={`Progress for ${name}`}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={percent}
          className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
        >
          <div className="h-full rounded-full bg-primary transition-[width] duration-500" style={{ width: `${percent}%` }} />
        </div>
      ) : null}
      {state === 'failed' && error ? <ErrorAlert error={error} /> : null}
    </li>
  )
}
