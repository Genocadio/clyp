'use client'

import { useEffect, useState } from 'react'
import { ArrowDownToLine, ArrowUpFromLine } from 'lucide-react'
import { SegmentedTabs } from '@/components/ui/segmented-tabs'
import { ReceiveFlow } from '@/features/access/receive-flow'
import { CreateShareFlow } from '@/features/create/create-share-flow'
import { useSessionUi } from '@/lib/session/session-ui-context'

type Mode = 'send' | 'receive'

const MODES = [
  { value: 'send', label: 'Send', icon: <ArrowUpFromLine className="size-5" aria-hidden /> },
  { value: 'receive', label: 'Receive', icon: <ArrowDownToLine className="size-5" aria-hidden /> },
] as const

/* Both panels stay mounted so an in-progress send or receive survives switching modes. */
export function HomeScreen() {
  const [mode, setMode] = useState<Mode>('send')
  const { activeMode } = useSessionUi()

  useEffect(() => {
    if (activeMode) setMode(activeMode)
  }, [activeMode])

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 md:gap-6">
      <div
        id="mode-panel-send"
        role="tabpanel"
        aria-labelledby="mode-send"
        hidden={mode !== 'send'}
        className="flex min-h-0 flex-1 flex-col"
      >
        <CreateShareFlow />
      </div>
      <div
        id="mode-panel-receive"
        role="tabpanel"
        aria-labelledby="mode-receive"
        hidden={mode !== 'receive'}
        className="flex min-h-0 flex-1 flex-col"
      >
        <ReceiveFlow />
      </div>
      {!activeMode ? (
        <div className="flex shrink-0 justify-center">
          <SegmentedTabs
            idPrefix="mode"
            label="Send or receive"
            options={MODES}
            value={mode}
            onChange={setMode}
            className="shadow-lg shadow-black/30"
          />
        </div>
      ) : null}
    </div>
  )
}
