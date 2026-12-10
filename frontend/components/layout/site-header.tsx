'use client'

import Link from 'next/link'
import { SiteMenu } from '@/components/layout/site-menu'
import { useSessionUi } from '@/lib/session/session-ui-context'

export function SiteHeader() {
  const { activeMode } = useSessionUi()
  if (activeMode) return null

  return (
    <header className="shrink-0">
      <div className="mx-auto flex h-16 w-full max-w-md items-center justify-between gap-3 px-4 md:max-w-5xl md:px-8">
        <Link href="/" className="text-lg font-semibold tracking-tight text-foreground">
          Clyp
        </Link>
        <div className="flex items-center gap-2">
          <SiteMenu />
        </div>
      </div>
    </header>
  )
}
