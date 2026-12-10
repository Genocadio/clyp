'use client'

import { useRouter } from 'next/navigation'
import { KeyEntryForm } from '@/features/manage/key-entry-form'
import { useManagementKeys } from '@/lib/auth/management-key-context'

export default function ManagePage() {
  const router = useRouter()
  const { rememberKey } = useManagementKeys()

  return (
    <div className="flex flex-1 items-center justify-center py-4">
      <KeyEntryForm
        onSubmit={(recovery) => {
          rememberKey(recovery.share_id, recovery.management_key, {
            managementExpiresAt: recovery.management_expires_at,
            recoveryHash: recovery.integrity_hash,
          })
          router.push(`/create?resume=${encodeURIComponent(recovery.share_id)}`)
        }}
      />
    </div>
  )
}
