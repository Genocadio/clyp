import type { Metadata } from 'next'
import Link from 'next/link'
import { PageIntro } from '@/components/layout/page-intro'
import { Panel } from '@/components/ui/panel'
import { ConnectionCheck } from '@/features/help/connection-check'

export const metadata: Metadata = {
  title: 'Help',
  description: 'Clyp connection and storage status.',
}

export default function HelpPage() {
  return (
    <div className="flex flex-1 items-center justify-center py-4">
      <div className="w-full max-w-2xl">
        <div className="text-center">
          <PageIntro title="Help" />
        </div>
        <Panel title="Connection" className="bg-background neu-raised">
          <ConnectionCheck />
        </Panel>
        <Panel title="No internet?" className="mt-4 bg-background neu-raised">
          <p className="text-sm text-muted-foreground">
            Two devices on the same Wi-Fi or hotspot can still send files directly by scanning each other&apos;s code.{' '}
            <Link href="/offline/" className="font-medium text-primary underline-offset-4 hover:underline">
              Connect without internet
            </Link>
          </p>
        </Panel>
      </div>
    </div>
  )
}
