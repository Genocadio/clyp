'use client'

import type { ReactNode } from 'react'
import { ApiProvider } from '@/lib/api/api-context'
import { ManagementKeyProvider } from '@/lib/auth/management-key-context'
import { SessionUiProvider } from '@/lib/session/session-ui-context'

export function Providers({ children }: { children: ReactNode }) {
  return (
    <SessionUiProvider>
      <ApiProvider>
        <ManagementKeyProvider>{children}</ManagementKeyProvider>
      </ApiProvider>
    </SessionUiProvider>
  )
}
