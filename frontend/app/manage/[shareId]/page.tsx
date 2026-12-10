'use client'

import { useParams, useRouter } from 'next/navigation'
import { PageIntro } from '@/components/layout/page-intro'
import { Alert } from '@/components/ui/alert'
import { KeyEntryForm } from '@/features/manage/key-entry-form'
import { ManageDashboard } from '@/features/manage/manage-dashboard'
import { useManagementKeys } from '@/lib/auth/management-key-context'
import { SHARE_ID_PATTERN } from '@/lib/validation'

export default function ManageSharePage() {
  const { shareId } = useParams<{ shareId: string }>()
  const router = useRouter()
  const { getKey, rememberKey, forgetKey } = useManagementKeys()

  if (!SHARE_ID_PATTERN.test(shareId)) {
    return (
      <>
        <PageIntro title="This share ID is not valid" />
        <Alert tone="danger" role="alert">
          Check the link or open the share from the Manage page.
        </Alert>
      </>
    )
  }

  const managementKey = getKey(shareId)

  if (!managementKey) {
    return (
      <div className="flex flex-1 items-center justify-center py-4">
        <KeyEntryForm
          lockedShareId={shareId}
          onSubmit={(recovery) => {
            rememberKey(recovery.share_id, recovery.management_key, {
              managementExpiresAt: recovery.management_expires_at,
              recoveryHash: recovery.integrity_hash,
            })
          }}
        />
      </div>
    )
  }

  return (
    <>
      <PageIntro title="Manage share">
        <span>
          Share ID <code className="font-mono text-foreground">{shareId}</code>. Changes take effect straight away.
        </span>
      </PageIntro>

      <ManageDashboard
      shareId={shareId}
      managementKey={managementKey}
      onForgetKey={() => forgetKey(shareId)}
      onDeleted={() => {
        forgetKey(shareId)
        router.push('/manage')
      }}
      />
    </>
  )
}
