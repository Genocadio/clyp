'use client'

import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from 'react'

interface RecoveryMetadata {
  managementExpiresAt: string
  recoveryHash: string
}

interface ManagementKeyContextValue {
  getKey: (shareId: string) => string | undefined
  getRecoveryMetadata: (shareId: string) => RecoveryMetadata | undefined
  rememberKey: (shareId: string, key: string, metadata?: RecoveryMetadata) => void
  forgetKey: (shareId: string) => void
}

const ManagementKeyContext = createContext<ManagementKeyContextValue | null>(null)

interface ManagementCredential extends RecoveryMetadata {
  key: string
}

/** Keeps management keys in memory; active workflows may separately save a
 * tab-scoped session credential so a refresh can reattach until the tab ends. */
export function ManagementKeyProvider({ children }: { children: ReactNode }) {
  const [keys, setKeys] = useState<Record<string, ManagementCredential>>({})

  const rememberKey = useCallback((shareId: string, key: string, metadata?: RecoveryMetadata) => {
    setKeys((previous) => ({
      ...previous,
      [shareId]: {
        key,
        managementExpiresAt: metadata?.managementExpiresAt ?? previous[shareId]?.managementExpiresAt ?? '',
        recoveryHash: metadata?.recoveryHash ?? previous[shareId]?.recoveryHash ?? '',
      },
    }))
  }, [])

  const forgetKey = useCallback((shareId: string) => {
    setKeys((previous) => {
      const next = { ...previous }
      delete next[shareId]
      return next
    })
  }, [])

  const value = useMemo<ManagementKeyContextValue>(
    () => ({
      getKey: (shareId) => keys[shareId]?.key,
      getRecoveryMetadata: (shareId) => {
        const credential = keys[shareId]
        if (!credential?.managementExpiresAt || !credential.recoveryHash) return undefined
        return {
          managementExpiresAt: credential.managementExpiresAt,
          recoveryHash: credential.recoveryHash,
        }
      },
      rememberKey,
      forgetKey,
    }),
    [keys, rememberKey, forgetKey],
  )

  return <ManagementKeyContext.Provider value={value}>{children}</ManagementKeyContext.Provider>
}

export function useManagementKeys(): ManagementKeyContextValue {
  const value = useContext(ManagementKeyContext)
  if (!value) throw new Error('useManagementKeys must be used inside ManagementKeyProvider.')
  return value
}
