'use client'

import { Archive, CheckCircle2, Loader2, X } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import type { Item } from '@/lib/api/types'
import { formatBytes, formatEta, formatPercent, formatSpeed } from '@/lib/format'
import { estimateRemainingSeconds } from '@/lib/transfer-rate'
import { useTransferRate } from '@/lib/use-transfer-rate'
import { useDownloadAll } from './use-download-all'

const PHASE_LABEL: Record<string, string> = {
  receiving: 'Downloading',
  zipping: 'Building ZIP',
  saving: 'Saving ZIP',
  completing: 'Finishing',
  finished: 'ZIP saved',
}

/** One button that downloads every file in the share as a single ZIP. Shown for two or more files. */
export function DownloadAllButton({ items, token, shareKey }: { items: Item[]; token: string; shareKey?: string }) {
  const { state, start, cancel, fileCount, tooLarge } = useDownloadAll(items, token, shareKey)
  const receiving = state.phase === 'receiving'
  const speed = useTransferRate(state.received, receiving)
  const remaining = receiving ? estimateRemainingSeconds(state.total, state.received, speed) : null
  if (fileCount < 2) return null

  const busy = receiving || state.phase === 'zipping' || state.phase === 'saving' || state.phase === 'completing'
  const label = `Download all ${fileCount} files as ZIP`

  return (
    <div className="flex flex-col gap-2 rounded-2xl bg-surface p-3">
      <div className="flex items-center gap-3">
        <span className="grid size-6 shrink-0 place-items-center">
          {state.phase === 'finished' ? (
            <CheckCircle2 className="size-5 text-success" aria-hidden />
          ) : busy ? (
            <Loader2 className="size-5 animate-spin text-primary" aria-hidden />
          ) : (
            <Archive className="size-5 text-muted-foreground" aria-hidden />
          )}
        </span>
        <div className="min-w-0 flex-1" aria-live="polite">
          <p className="truncate text-sm font-medium text-foreground">
            {PHASE_LABEL[state.phase] ?? `All ${fileCount} files`}
          </p>
          <p className="truncate text-xs text-muted-foreground">
            {receiving
              ? `${formatBytes(state.received)} / ${formatBytes(state.total)}${remaining !== null ? ` · ${formatSpeed(speed)} · ${formatEta(remaining)} left` : ''}`
              : tooLarge
                ? `${formatBytes(state.total)} · too large for one ZIP, download files one at a time`
                : `${formatBytes(state.total)} · ZIP`}
          </p>
        </div>
        {busy ? (
          receiving ? (
            <Button type="button" variant="ghost" size="icon-lg" className="size-11 rounded-full" onClick={cancel} aria-label="Cancel ZIP download" title="Cancel">
              <X className="size-5" aria-hidden />
            </Button>
          ) : null
        ) : state.phase !== 'finished' && !tooLarge ? (
          <Button type="button" size="icon-lg" className="size-11 rounded-full" onClick={() => void start()} aria-label={label} title={label}>
            <Archive className="size-5" aria-hidden />
          </Button>
        ) : null}
      </div>
      {receiving ? (
        <div
          role="progressbar"
          aria-label="ZIP download progress"
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={formatPercent(state.received, state.total)}
          className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
        >
          <div className="h-full rounded-full bg-primary transition-[width] duration-300" style={{ width: `${formatPercent(state.received, state.total)}%` }} />
        </div>
      ) : null}
      {state.notice ? <p className="text-xs text-muted-foreground">{state.notice}</p> : null}
      {state.phase === 'failed' && state.error ? <ErrorAlert error={state.error} /> : null}
    </div>
  )
}
