'use client'

import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'

type ProcessState = 'reachable' | 'unreachable'
type ReadyState = 'ready' | 'not_ready' | 'unreachable'

interface CheckResult {
  process: ProcessState
  ready: ReadyState
}

export function ConnectionCheck() {
  const { api, config } = useApi()
  const [checking, setChecking] = useState(false)
  const [result, setResult] = useState<CheckResult | null>(null)

  async function check() {
    setChecking(true)
    const process: ProcessState = await api
      .health()
      .then(() => 'reachable' as const)
      .catch(() => 'unreachable' as const)
    const ready: ReadyState = await api
      .ready()
      .then(() => 'ready' as const)
      .catch((error: unknown) =>
        error instanceof ApiError && error.status > 0 ? ('not_ready' as const) : ('unreachable' as const),
      )
    setResult({ process, ready })
    setChecking(false)
  }

  const location =
    config.deployment === 'cloud'
      ? 'Clyp Cloud needs this site and the internet to be reachable.'
      : 'Clyp Local needs the local server and this network to be reachable. It does not need the internet.'

  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm leading-relaxed text-muted-foreground">{location}</p>
      <div>
        <Button variant="outline" size="lg" className="h-11 px-4" onClick={check} disabled={checking}>
          {checking ? 'Checking…' : 'Check connection'}
        </Button>
      </div>
      <div role="status" aria-live="polite" className="flex flex-col gap-2 text-sm">
        {result ? (
          <>
            <p className="text-foreground">
              Service: {result.process === 'reachable' ? 'reachable' : 'cannot be reached from this device'}
            </p>
            <p className="text-foreground">
              Readiness:{' '}
              {result.ready === 'ready'
                ? 'ready to accept requests'
                : result.ready === 'not_ready'
                  ? 'not ready yet; try again shortly'
                  : 'cannot be checked'}
            </p>
          </>
        ) : null}
      </div>
    </div>
  )
}
