'use client'

import { useEffect, useState } from 'react'
import { usePathname, useRouter } from 'next/navigation'
import { PageIntro } from '@/components/layout/page-intro'
import { Alert } from '@/components/ui/alert'
import { KeyEntryForm } from '@/features/manage/key-entry-form'
import { ManageDashboard } from '@/features/manage/manage-dashboard'
import { useManagementKeys } from '@/lib/auth/management-key-context'
import { loadPersistedSession } from '@/lib/session/session-persistence'
import { ACTIVE_SHARE_SESSION_KEY } from '@/lib/session/session-ui-context'
import { SHARE_ID_PATTERN } from '@/lib/validation'
import { BootSkeleton } from '@/components/ui/skeleton'

export default function ManagePage() {
  const router = useRouter()
  const pathname = usePathname()
  const [routePath, setRoutePath] = useState<string | null>(null)
  const { getKey, rememberKey, forgetKey } = useManagementKeys()
  useEffect(() => {
    setRoutePath(pathname)
    const persisted = loadPersistedSession<{
      shareId?: string
      managementKey?: string
      managementExpiresAt?: string
      recoveryHash?: string
    }>(ACTIVE_SHARE_SESSION_KEY)
    if (!persisted?.shareId || !persisted.managementKey || !SHARE_ID_PATTERN.test(persisted.shareId)) return
    const segments = pathname.split('/').filter(Boolean)
    const targetShareId = segments.length === 2 && segments[0] === 'manage' ? segments[1] : ''
    if (!targetShareId) {
      rememberKey(persisted.shareId, persisted.managementKey, {
        managementExpiresAt: persisted.managementExpiresAt ?? '',
        recoveryHash: persisted.recoveryHash ?? '',
      })
      router.replace('/')
      return
    }
    if (decodeURIComponent(targetShareId) === persisted.shareId && !getKey(persisted.shareId)) {
      rememberKey(persisted.shareId, persisted.managementKey, {
        managementExpiresAt: persisted.managementExpiresAt ?? '',
        recoveryHash: persisted.recoveryHash ?? '',
      })
    }
  }, [getKey, pathname, rememberKey, router])
  if (routePath === null) return <BootSkeleton />

  const segments = routePath.split('/').filter(Boolean)
  const rawShareId = segments.length === 2 && segments[0] === 'manage' ? segments[1] : ''
  let shareId = rawShareId
  try {
    shareId = decodeURIComponent(rawShareId)
  } catch {
    shareId = ''
  }

  if (rawShareId) {
    if (!SHARE_ID_PATTERN.test(shareId)) {
      return (
        <section className="mx-auto my-auto flex w-full max-w-xl flex-col gap-4 rounded-3xl bg-background p-6 text-center neu-raised sm:p-8">
          <PageIntro title="This share ID is not valid" />
          <Alert tone="danger" role="alert">
            Check the link or open the share from the Manage page.
          </Alert>
        </section>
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
      <div className="mx-auto w-full max-w-3xl py-2">
        <div className="text-center">
          <PageIntro title="Manage share">
            <span>Changes take effect straight away.</span>
          </PageIntro>
        </div>
        <ManageDashboard
          shareId={shareId}
          managementKey={managementKey}
          onForgetKey={() => forgetKey(shareId)}
          onDeleted={() => {
            forgetKey(shareId)
            router.push('/manage')
          }}
        />
      </div>
    )
  }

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
