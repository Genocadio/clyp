'use client'

import { useEffect, useState } from 'react'
import { usePathname } from 'next/navigation'
import { Alert } from '@/components/ui/alert'
import { ReceiveFlow } from '@/features/access/receive-flow'
import { SHARE_ID_PATTERN } from '@/lib/validation'
import { BootSkeleton } from '@/components/ui/skeleton'

export default function SharedLinkPage() {
  const pathname = usePathname()
  const [routePath, setRoutePath] = useState<string | null>(null)
  useEffect(() => setRoutePath(pathname), [pathname])
  if (routePath === null) return <BootSkeleton />

  const segment = routePath.split('/').filter(Boolean).at(-1) ?? ''
  let shareId = segment
  try {
    shareId = decodeURIComponent(segment)
  } catch {
    shareId = ''
  }

  if (!SHARE_ID_PATTERN.test(shareId)) {
    return (
      <Alert tone="danger" role="alert" title="Invalid link">
        Ask the sender for a new link.
      </Alert>
    )
  }

  return <ReceiveFlow expectedShareId={shareId} />
}
