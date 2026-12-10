import type { Metadata } from 'next'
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
      </div>
    </div>
  )
}
