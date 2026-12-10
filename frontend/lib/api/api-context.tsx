'use client'

import { createContext, useContext, useMemo, type ReactNode } from 'react'
import useSWR from 'swr'
import { BootSkeleton } from '@/components/ui/skeleton'
import { loadRuntimeConfig, RuntimeConfigError, type RuntimeConfig } from '@/lib/config/runtime-config'
import { createApiClient, type ApiClient, type Transport } from './client'

const RUNTIME_CONFIG_KEY = 'clyp-runtime-config'

interface ApiContextValue {
  api: ApiClient
  config: RuntimeConfig
}

const ApiContext = createContext<ApiContextValue | null>(null)

function transportFor(config: RuntimeConfig): Transport {
  if (config.transport !== 'http') throw new RuntimeConfigError('Only the HTTP transport is supported.')
  return (input, init) => fetch(input, init)
}

export function ApiProvider({ children }: { children: ReactNode }) {
  const { data: config, error } = useSWR(RUNTIME_CONFIG_KEY, loadRuntimeConfig, {
    revalidateOnFocus: false,
    shouldRetryOnError: false,
  })

  const value = useMemo<ApiContextValue | null>(() => {
    if (!config) return null
    return { api: createApiClient(config.apiBasePath, transportFor(config)), config }
  }, [config])

  if (error) {
    const message =
      error instanceof RuntimeConfigError
        ? error.message
        : 'The deployment configuration could not be loaded.'
    return (
      <div role="alert" className="mx-auto w-full max-w-3xl px-4 py-12 sm:px-6">
        <h1 className="text-2xl font-semibold tracking-tight">Clyp cannot start</h1>
        <p className="mt-3 text-muted-foreground">{message} Clyp will not guess a backend.</p>
      </div>
    )
  }

  if (!value) {
    return <BootSkeleton />
  }

  return <ApiContext.Provider value={value}>{children}</ApiContext.Provider>
}

export function useApi(): ApiContextValue {
  const value = useContext(ApiContext)
  if (!value) throw new Error('useApi must be used inside ApiProvider.')
  return value
}
