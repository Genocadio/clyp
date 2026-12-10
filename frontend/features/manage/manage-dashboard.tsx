'use client'

import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Panel } from '@/components/ui/panel'
import { ItemListSkeleton, ManageSkeleton } from '@/components/ui/skeleton'
import { ApiError } from '@/lib/api/client'
import { AccessSection } from './access-section'
import { AddNoteForm, ContentList } from './content-section'
import { LifecycleSection } from './lifecycle-section'
import { ResumeUploadsSection } from './resume-uploads-section'
import { ShareSettingsForm, SharePanel } from './share-summary'
import { useManagedShare } from './use-managed-share'

const KEY_REJECTED_CODES = new Set(['invalid_credentials', 'forbidden', 'missing_credentials', 'share_not_found'])

interface ManageDashboardProps {
  shareId: string
  managementKey: string
  onForgetKey: () => void
  onDeleted: () => void
}

export function ManageDashboard({ shareId, managementKey, onForgetKey, onDeleted }: ManageDashboardProps) {
  const { share, items, uploads, requests, refreshAll } = useManagedShare(shareId, managementKey)

  if (share.error) {
    const keyRejected = share.error instanceof ApiError && KEY_REJECTED_CODES.has(share.error.code)
    return (
      <div className="flex flex-col gap-4">
        <ErrorAlert error={share.error} onRetry={() => void share.mutate()} />
        {keyRejected ? (
          <div>
            <Button variant="outline" size="lg" className="h-11 px-4" onClick={onForgetKey}>
              Enter a different key
            </Button>
          </div>
        ) : null}
      </div>
    )
  }

  if (!share.data) {
    return <ManageSkeleton />
  }

  const current = share.data.share
  const onChanged = () => void refreshAll()
  const openUploads = uploads.data?.uploads.filter((upload) => upload.status === 'in_progress') ?? []

  return (
    <div className="flex flex-col gap-6">
      <SharePanel share={current}>
        {current.status === 'pending' ? (
          <ShareSettingsForm shareId={shareId} managementKey={managementKey} share={current} onChanged={onChanged} />
        ) : null}
      </SharePanel>

      <Panel title="Content">
        <div className="flex flex-col gap-8">
          {items.error ? <ErrorAlert error={items.error} /> : null}
          {items.data ? <ContentList items={items.data.items} /> : <ItemListSkeleton rows={3} />}
          <div className="flex flex-col gap-3 border-t border-border pt-6">
            <h3 className="text-base font-semibold text-foreground">Add a text note</h3>
            <AddNoteForm shareId={shareId} managementKey={managementKey} share={current} onChanged={onChanged} />
          </div>
        </div>
      </Panel>

      <Panel
        title="Resume an upload"
        description="Needs the original file."
      >
        {uploads.error ? <ErrorAlert error={uploads.error} /> : null}
        {!uploads.error && uploads.data && openUploads.length === 0 ? (
          <Alert>No uploads are waiting. Uploads you start from Create appear here until they finish.</Alert>
        ) : null}
        {uploads.data ? (
          <ResumeUploadsSection
            shareId={shareId}
            managementKey={managementKey}
            uploads={uploads.data.uploads}
            onChanged={onChanged}
          />
        ) : null}
      </Panel>

      <Panel title="Access">
        <AccessSection
          shareId={shareId}
          managementKey={managementKey}
          share={current}
          requests={requests.data?.requests ?? []}
          onChanged={onChanged}
        />
      </Panel>

      <Panel title="Lifecycle">
        <LifecycleSection
          shareId={shareId}
          managementKey={managementKey}
          share={current}
          onChanged={onChanged}
          onDeleted={onDeleted}
          onForgetKey={onForgetKey}
        />
      </Panel>
    </div>
  )
}
