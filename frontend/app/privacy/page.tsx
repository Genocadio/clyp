import type { Metadata } from 'next'
import { PageIntro } from '@/components/layout/page-intro'
import { Panel } from '@/components/ui/panel'

export const metadata: Metadata = {
  title: 'Privacy',
  description: 'What Clyp stores and for how long.',
}

export default function PrivacyPage() {
  return (
    <div className="flex flex-1 items-center justify-center py-4">
      <div className="w-full max-w-3xl">
        <div className="text-center">
          <PageIntro title="Privacy" />
        </div>
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <Panel title="Storage" className="bg-background neu-raised">
            <p className="text-sm leading-relaxed text-muted-foreground">
              Link shares stay on the server until they expire or are deleted. Direct-room files are stored in this browser until End session; abandoned files expire after 20 minutes. If you explicitly convert a direct room to a link, its files are uploaded to the server and local copies remain until those uploads complete. Browser-stored files are not app-level encrypted.
            </p>
          </Panel>
          <Panel title="Keys" className="bg-background neu-raised">
            <p className="text-sm leading-relaxed text-muted-foreground">
              Active session keys stay in this tab and survive refresh. A management key can be recovered only from the optional private .cls recovery file.
            </p>
          </Panel>
        </div>
      </div>
    </div>
  )
}
