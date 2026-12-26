'use client'

import { useEffect } from 'react'
import { APP_BASE_PATH } from '@/lib/config/runtime-config'

/**
 * Registers public/sw.js, which lets the installed app receive files and text
 * from the phone's share menu. Production only: a dev worker would outlive the
 * dev server and confuse reloads.
 */
export function ServiceWorkerRegistrar() {
  useEffect(() => {
    if (process.env.NODE_ENV !== 'production' || !('serviceWorker' in navigator)) return
    void navigator.serviceWorker
      .register(`${APP_BASE_PATH}/sw.js`, { scope: `${APP_BASE_PATH}/` })
      .catch(() => undefined)
  }, [])
  return null
}
