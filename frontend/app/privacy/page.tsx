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
          <Panel title="Storage & Encryption" className="bg-background neu-raised">
            <p className="text-sm leading-relaxed text-muted-foreground">
              <strong className="font-medium text-foreground">Live rooms and offline transfers</strong> are end-to-end
              encrypted between devices over HTTPS — even when relayed through the server, the server only sees
              encrypted frames and cannot read filenames or file bytes. Received files stay in your browser until you
              end the session (abandoned files expire after 20 minutes) and are not encrypted at rest inside browser
              storage.
            </p>
            <p className="mt-3 text-sm leading-relaxed text-muted-foreground">
              <strong className="font-medium text-foreground">Link shares</strong> are uploaded to server storage until
              they expire or are deleted, and are <em>not</em> end-to-end encrypted. If you convert a live room into a
              link share, its files are uploaded to the server.
            </p>
          </Panel>
          <Panel title="Keys" className="bg-background neu-raised">
            <p className="text-sm leading-relaxed text-muted-foreground">
              Live-room encryption keys are ephemeral per tab and verified with 7 security emoji. Active share session
              keys stay in this tab and survive refresh; a share management key can be recovered only from the optional
              private .cls recovery file.
            </p>
          </Panel>
        </div>
      </div>
    </div>
  )
}
