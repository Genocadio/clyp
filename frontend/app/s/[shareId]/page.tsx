import type { Metadata } from 'next'
import { Alert } from '@/components/ui/alert'
import { ReceiveFlow } from '@/features/access/receive-flow'
import { SHARE_ID_PATTERN } from '@/lib/validation'

export const metadata: Metadata = {
  title: 'Receive',
  description: 'Enter the code to open this share.',
  robots: { index: false, follow: false },
}

export default async function SharedLinkPage({ params }: { params: Promise<{ shareId: string }> }) {
  const { shareId } = await params

  if (!SHARE_ID_PATTERN.test(shareId)) {
    return (
      <Alert tone="danger" role="alert" title="Invalid link">
        Ask the sender for a new link.
      </Alert>
    )
  }

  return <ReceiveFlow expectedShareId={shareId} />
}
