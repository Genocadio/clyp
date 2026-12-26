'use client'

import { useEffect, type ReactNode } from 'react'
import { ApiProvider } from '@/lib/api/api-context'
import { ManagementKeyProvider } from '@/lib/auth/management-key-context'
import { NearbyProvider } from '@/lib/nearby/nearby-context'
import { sweepStaleOpfsTransfers } from '@/lib/session/opfs-stream'
import { SessionUiProvider } from '@/lib/session/session-ui-context'
import { ServiceWorkerRegistrar } from './service-worker-registrar'

export function Providers({ children }: { children: ReactNode }) {
  useEffect(() => {
    void sweepStaleOpfsTransfers()
  }, [])

  return (
    <SessionUiProvider>
      <ServiceWorkerRegistrar />
      <ApiProvider>
        <NearbyProvider>
          <ManagementKeyProvider>{children}</ManagementKeyProvider>
        </NearbyProvider>
      </ApiProvider>
    </SessionUiProvider>
  )
}
