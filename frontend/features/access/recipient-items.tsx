'use client'

import useSWR from 'swr'
import { LogOut, RotateCcw, ShieldCheck } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ItemListSkeleton } from '@/components/ui/skeleton'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'
import type { RecipientSession } from '@/lib/api/types'
import { formatShortDateTime } from '@/lib/format'
import { DownloadAllButton } from './download-all-button'
import { DownloadItem } from './download-item'

const ENDED_CODES = new Set(['session_expired', 'invalid_credentials', 'missing_credentials', 'share_unavailable'])

interface RecipientItemsProps {
  session: RecipientSession
  shareKey?: string
  onEnd: () => void
}

export function RecipientItems({ session, shareKey, onEnd }: RecipientItemsProps) {
  const { api } = useApi()
  const token = session.capability_token
  const { data, error, isLoading } = useSWR(['recipient-items', token] as const, ([, capability]) =>
    api.listRecipientItems(capability),
  )
  const accessEnded = error instanceof ApiError && ENDED_CODES.has(error.code)

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <div className="flex items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="text-base font-medium text-muted-foreground">
            <time dateTime={session.expires_at}>{formatShortDateTime(session.expires_at)}</time>
          </h2>
          {shareKey ? (
            <span className="inline-flex items-center gap-1 rounded-full bg-success/10 px-2.5 py-0.5 text-xs font-medium text-success">
              <ShieldCheck className="size-3.5" aria-hidden />
              End-to-end encrypted
            </span>
          ) : null}
        </div>
        <Button type="button" variant="ghost" size="icon-lg" className="rounded-full" onClick={onEnd} aria-label="End session" title="End session">
          <LogOut className="size-5" aria-hidden />
        </Button>
      </div>

      {isLoading ? <ItemListSkeleton rows={3} /> : null}

      {error ? (
        <div className="flex flex-col gap-3">
          <ErrorAlert error={error} />
          {accessEnded ? (
            <Button type="button" variant="outline" size="icon-lg" className="h-12 w-full rounded-2xl" onClick={onEnd} aria-label="Enter code again" title="Enter code again">
              <RotateCcw className="size-5" aria-hidden />
            </Button>
          ) : null}
        </div>
      ) : null}

      {data && data.items.length > 1 ? <DownloadAllButton items={data.items} token={token} shareKey={shareKey} /> : null}

      {data && data.items.length > 0 ? (
        <ul aria-label="Shared items" className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto">
          {data.items.map((item) => (
            <DownloadItem key={item.id} item={item} token={token} shareKey={shareKey} />
          ))}
        </ul>
      ) : null}
    </div>
  )
}
