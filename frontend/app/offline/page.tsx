import type { Metadata } from 'next'
import { PageIntro } from '@/components/layout/page-intro'
import { Panel } from '@/components/ui/panel'
import { OfflineTransfer } from '@/features/offline/offline-transfer'

export const metadata: Metadata = {
  title: 'Offline',
  description: 'Send files between two devices on the same network with no internet.',
}

export default function OfflinePage() {
  return (
    <div className="flex flex-1 items-center justify-center py-4">
      <div className="w-full max-w-xl">
        <div className="text-center">
          <PageIntro title="No internet" />
        </div>
        <Panel className="bg-background neu-raised">
          <OfflineTransfer />
        </Panel>
      </div>
    </div>
  )
}
