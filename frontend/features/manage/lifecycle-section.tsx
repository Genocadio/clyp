'use client'

import { useState } from 'react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { EndShareSessionDialog } from '@/components/ui/end-share-session-dialog'
import { SelectField } from '@/components/ui/field'
import { useApi } from '@/lib/api/api-context'
import type { Share } from '@/lib/api/types'
import {
  buildRecoveryFile,
  RECOVERY_FILE_EXTENSION,
  RECOVERY_FILE_MIME,
} from '@/lib/auth/recovery-file'
import { LIFETIME_OPTIONS } from '@/lib/validation'

type LifecycleAction = 'close' | 'revoke' | 'delete'

interface LifecycleSectionProps {
  shareId: string
  managementKey: string
  share: Share
  onChanged: () => void
  onDeleted: () => void
  onForgetKey: () => void
}

const DIALOG_COPY: Record<LifecycleAction, { title: string; body: string; confirm: string; destructive: boolean }> = {
  close: {
    title: 'Close this share to new content?',
    body: 'No new files or notes can be added. Recipients with a valid code can still open the share until it expires.',
    confirm: 'Close share',
    destructive: false,
  },
  revoke: {
    title: 'Revoke access?',
    body: 'Access codes and recipient sessions stop working right away. The content stays stored until you delete the share.',
    confirm: 'Revoke access',
    destructive: true,
  },
  delete: {
    title: 'Delete this share permanently?',
    body: 'This removes the whole share, including every file, note, and pending upload. Individual items cannot be deleted on their own. This cannot be undone.',
    confirm: 'Delete share',
    destructive: true,
  },
}

export function LifecycleSection({ shareId, managementKey, share, onChanged, onDeleted, onForgetKey }: LifecycleSectionProps) {
  const { api } = useApi()
  const [pending, setPending] = useState<LifecycleAction | null>(null)
  const [endDialogOpen, setEndDialogOpen] = useState(false)
  const [endError, setEndError] = useState<unknown>(null)
  const [extendSeconds, setExtendSeconds] = useState(String(LIFETIME_OPTIONS[1].seconds))
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)

  const canClose = share.status === 'pending' || share.status === 'active'
  const canRevoke = share.status === 'active' || share.status === 'closed'
  const canExtend = share.status === 'active'

  async function confirm() {
    if (!pending) return
    setBusy(true)
    setError(null)
    try {
      if (pending === 'close') await api.closeShare(shareId, managementKey)
      if (pending === 'revoke') await api.revokeShare(shareId, managementKey)
      if (pending === 'delete') {
        await api.deleteShare(shareId, managementKey)
        setPending(null)
        onDeleted()
        return
      }
      setPending(null)
      onChanged()
    } catch (caught) {
      setError(caught)
    } finally {
      setBusy(false)
    }
  }

  async function extend() {
    setError(null)
    setBusy(true)
    try {
      await api.extendShare(shareId, managementKey, Number(extendSeconds))
      onChanged()
    } catch (caught) {
      setError(caught)
    } finally {
      setBusy(false)
    }
  }

  async function downloadRecoveryAndEnd() {
    setBusy(true)
    setEndError(null)
    try {
      const bundle = await api.issueShareRecovery(shareId, managementKey)
      const contents = buildRecoveryFile(
        bundle.share_id,
        managementKey,
        bundle.management_token_expires_at,
        bundle.recovery_hash,
      )
      const url = URL.createObjectURL(new Blob([contents], { type: RECOVERY_FILE_MIME }))
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = `clyp-${shareId}${RECOVERY_FILE_EXTENSION}`
      anchor.click()
      window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
      await api.detachShare(shareId, managementKey, true)
      setEndDialogOpen(false)
      onForgetKey()
    } catch (caught) {
      setEndError(caught)
    } finally {
      setBusy(false)
    }
  }

  async function leaveLinkActive() {
    setBusy(true)
    setEndError(null)
    try {
      await api.detachShare(shareId, managementKey, true)
      setEndDialogOpen(false)
      onForgetKey()
    } catch (caught) {
      setEndError(caught)
    } finally {
      setBusy(false)
    }
  }

  async function deleteShareAndEnd() {
    setBusy(true)
    setEndError(null)
    try {
      await api.deleteShare(shareId, managementKey)
      setEndDialogOpen(false)
      onDeleted()
    } catch (caught) {
      setEndError(caught)
    } finally {
      setBusy(false)
    }
  }

  const dialog = DIALOG_COPY[pending ?? 'close']

  return (
    <div className="flex flex-col gap-8">
      {canExtend ? (
        <div className="flex flex-col gap-4">
          <SelectField
            id="lifecycle-extend"
            label="Extend by"
            value={extendSeconds}
            onChange={(event) => setExtendSeconds(event.currentTarget.value)}
            options={LIFETIME_OPTIONS.map((option) => ({ value: String(option.seconds), label: option.label }))}
            hint="The share cannot run longer than 30 days from its first upload."
          />
          <div>
            <Button variant="outline" size="lg" className="h-11 px-4" onClick={extend} disabled={busy}>
              Extend lifetime
            </Button>
          </div>
        </div>
      ) : null}

      <div className="flex flex-col gap-3 border-t border-border pt-6">
        <p className="text-sm font-medium text-foreground">Stop access or delete</p>
        <p className="text-sm text-muted-foreground">
          Closing stops new uploads. Revoking stops access codes. Deleting removes everything.
        </p>
        <div className="flex flex-col gap-3 sm:flex-row sm:flex-wrap">
          {canClose ? (
            <Button variant="outline" size="lg" className="h-11 px-4" onClick={() => setPending('close')} disabled={busy}>
              Close to new content
            </Button>
          ) : null}
          {canRevoke ? (
            <Button variant="outline" size="lg" className="h-11 px-4" onClick={() => setPending('revoke')} disabled={busy}>
              Revoke access
            </Button>
          ) : null}
          <Button
            size="lg"
            className="h-11 bg-destructive px-4 text-destructive-foreground hover:bg-destructive/90"
            onClick={() => setPending('delete')}
            disabled={busy}
          >
            Delete share
          </Button>
        </div>
      </div>

      <div className="flex flex-col gap-3 border-t border-border pt-6">
        <p className="text-sm text-muted-foreground">
          End this management session, leave the link active, or delete the share permanently.
        </p>
        <div>
          <Button
            variant="outline"
            size="lg"
            className="h-11 px-4"
            onClick={() => {
              setEndError(null)
              setEndDialogOpen(true)
            }}
            disabled={busy}
          >
            End session
          </Button>
        </div>
      </div>

      {error ? <ErrorAlert error={error} /> : null}

      <EndShareSessionDialog
        open={endDialogOpen}
        recoveryGenerated
        busy={busy}
        error={endError}
        onDownloadRecoveryAndEnd={() => void downloadRecoveryAndEnd()}
        onLeaveActive={() => void leaveLinkActive()}
        onDeleteShare={() => void deleteShareAndEnd()}
        onClose={() => {
          if (!busy) setEndDialogOpen(false)
        }}
      />

      <ConfirmDialog
        open={pending !== null}
        title={dialog.title}
        confirmLabel={dialog.confirm}
        destructive={dialog.destructive}
        busy={busy}
        onConfirm={() => void confirm()}
        onClose={() => setPending(null)}
      >
        {dialog.body}
      </ConfirmDialog>
    </div>
  )
}
