'use client'

import type { ReactNode } from 'react'
import { CheckCircle2, Download, FileText, Loader2, NotebookText, RotateCw, Save, X } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { formatBytes, formatPercent } from '@/lib/format'
import type { Item } from '@/lib/api/types'
import { useDownload } from './use-download'

const STATUS_LABEL: Record<string, string> = {
  claiming: 'Preparing',
  receiving: 'Receiving',
  interrupted: 'Connection lost',
  received: 'Ready',
  saving: 'Saving',
  completing: 'Finishing',
  completion_failed: 'Not recorded',
  finished: 'Saved',
  cancelled: 'Cancelled',
  failed: 'Failed',
}

function ActionButton({ label, onClick, icon, tone = 'primary' }: { label: string; onClick: () => void; icon: ReactNode; tone?: 'primary' | 'ghost' }) {
  return (
    <Button
      type="button"
      variant={tone === 'primary' ? 'default' : 'ghost'}
      size="icon-lg"
      className="size-11 rounded-full"
      onClick={onClick}
      aria-label={label}
      title={label}
    >
      {icon}
    </Button>
  )
}

export function DownloadItem({ item, token, shareKey }: { item: Item; token: string; shareKey?: string }) {
  const { state, start, save, cancel, retryCompletion } = useDownload(item, token, shareKey)
  const displayName = state.decryptedName ?? item.name
  const Icon = item.kind === 'text' ? NotebookText : FileText
  const percent = state.phase === 'finished' ? 100 : formatPercent(state.received, item.size)
  const showBar = state.phase === 'receiving' || state.phase === 'claiming' || state.phase === 'interrupted'

  let actions: ReactNode
  switch (state.phase) {
    case 'idle':
    case 'cancelled':
      actions = <ActionButton label={`Download ${item.name}`} onClick={() => void start()} icon={<Download className="size-5" aria-hidden />} />
      break
    case 'failed':
      actions = <ActionButton label={`Retry ${item.name}`} onClick={() => void start()} icon={<RotateCw className="size-5" aria-hidden />} />
      break
    case 'claiming':
    case 'receiving':
      actions = <ActionButton label="Cancel" tone="ghost" onClick={() => void cancel()} icon={<X className="size-5" aria-hidden />} />
      break
    case 'interrupted':
      actions = (
        <>
          <ActionButton label={`Resume ${item.name}`} onClick={() => void start()} icon={<RotateCw className="size-5" aria-hidden />} />
          <ActionButton label="Cancel" tone="ghost" onClick={() => void cancel()} icon={<X className="size-5" aria-hidden />} />
        </>
      )
      break
    case 'received':
      actions = (
        <>
          <ActionButton label={`Save ${item.name}`} onClick={() => void save()} icon={<Save className="size-5" aria-hidden />} />
          <ActionButton label="Cancel" tone="ghost" onClick={() => void cancel()} icon={<X className="size-5" aria-hidden />} />
        </>
      )
      break
    case 'completion_failed':
      actions = <ActionButton label="Retry" onClick={retryCompletion} icon={<RotateCw className="size-5" aria-hidden />} />
      break
    case 'saving':
    case 'completing':
      actions = <Loader2 className="size-5 animate-spin text-primary" aria-label={STATUS_LABEL[state.phase]} />
      break
    case 'finished':
      actions = <CheckCircle2 className="size-6 animate-pop text-success" aria-label="Saved" />
      break
  }

  return (
    <li className="flex flex-col gap-3 rounded-3xl bg-surface p-4">
      <div className="flex items-center gap-3">
        <span className="grid size-11 shrink-0 place-items-center rounded-2xl bg-accent text-accent-foreground">
          <Icon className="size-5" aria-hidden />
        </span>
        <div className="min-w-0 flex-1">
          <p className="truncate font-medium text-foreground" title={displayName}>
            {displayName}
          </p>
          <p role="status" aria-live="polite" className="text-xs text-muted-foreground">
            {state.phase === 'receiving' ? `${formatBytes(state.received)} / ${formatBytes(item.size)}` : STATUS_LABEL[state.phase] ?? formatBytes(item.size)}
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-1">{actions}</div>
      </div>

      {showBar ? (
        <div
          role="progressbar"
          aria-label={`Progress for ${item.name}`}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={percent}
          className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
        >
          <div className="h-full rounded-full bg-primary transition-[width] duration-300" style={{ width: `${percent}%` }} />
        </div>
      ) : null}

      {state.preview !== undefined ? (
        <pre className="max-h-48 overflow-auto rounded-2xl bg-muted p-4 font-sans text-sm leading-relaxed break-words whitespace-pre-wrap text-foreground">
          {state.preview}
        </pre>
      ) : null}

      {state.error && (state.phase === 'failed' || state.phase === 'interrupted' || state.phase === 'completion_failed') ? (
        <ErrorAlert error={state.error} />
      ) : null}
    </li>
  )
}
