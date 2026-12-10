'use client'

import useSWR from 'swr'
import { useApi } from '@/lib/api/api-context'

/**
 * Management reads for one share. Keys include the management key so cached data
 * never crosses between shares. All data stays in memory.
 */
export function useManagedShare(shareId: string, managementKey: string) {
  const { api } = useApi()
  const scope = [shareId, managementKey] as const

  const share = useSWR(['managed-share', ...scope] as const, ([, id, key]) => api.getShare(id, key), {
    shouldRetryOnError: false,
  })
  const items = useSWR(['managed-items', ...scope] as const, ([, id, key]) => api.listItems(id, key))
  const uploads = useSWR(['managed-uploads', ...scope] as const, ([, id, key]) => api.listUploads(id, key))
  const requests = useSWR(
    ['managed-requests', ...scope] as const,
    ([, id, key]) => api.listAccessRequests(id, key),
    { refreshInterval: 15_000 },
  )

  async function refreshAll() {
    await Promise.all([share.mutate(), items.mutate(), uploads.mutate(), requests.mutate()])
  }

  return { share, items, uploads, requests, refreshAll }
}
