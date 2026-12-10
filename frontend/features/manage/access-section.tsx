'use client'

import { useState } from 'react'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { CheckboxField } from '@/components/ui/field'
import { CopyableValue } from '@/components/ui/copyable-value'
import { useApi } from '@/lib/api/api-context'
import type { AccessRequest, CodeIssue, Share } from '@/lib/api/types'
import { formatDateTime } from '@/lib/format'

interface AccessSectionProps {
  shareId: string
  managementKey: string
  share: Share
  requests: AccessRequest[]
  onChanged: () => void
}

export function AccessSection({ shareId, managementKey, share, requests, onChanged }: AccessSectionProps) {
  const { api } = useApi()
  const [requireApproval, setRequireApproval] = useState(false)
  const [issued, setIssued] = useState<CodeIssue | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const [decidingId, setDecidingId] = useState<string | null>(null)
  const canIssue = share.status === 'active'

  async function issueCode() {
    setBusy(true)
    setError(null)
    try {
      setIssued(await api.issueAccessCode(managementKey, requireApproval))
      onChanged()
    } catch (caught) {
      setError(caught)
    } finally {
      setBusy(false)
    }
  }

  async function decide(request: AccessRequest, decision: 'approve' | 'reject') {
    setDecidingId(request.id)
    setError(null)
    try {
      await api.decideAccessRequest(request.id, managementKey, decision)
      onChanged()
    } catch (caught) {
      setError(caught)
    } finally {
      setDecidingId(null)
    }
  }

  return (
    <div className="flex flex-col gap-8">
      <section aria-labelledby="codes-heading" className="flex flex-col gap-4">
        <h3 id="codes-heading" className="text-base font-semibold text-foreground">
          Numeric access code
        </h3>
        <p className="text-sm leading-relaxed text-muted-foreground">
          Replaces the current code.
        </p>
        {canIssue ? (
          <CheckboxField
            id="manage-requireApproval"
            label="Ask me before recipients can open the share"
            checked={requireApproval}
            onChange={setRequireApproval}
          />
        ) : (
          <Alert>Codes can be created once the share is active. Add a file or note first.</Alert>
        )}
        <div>
          <Button variant="outline" size="lg" className="h-11 px-4" onClick={issueCode} disabled={!canIssue || busy}>
            {busy ? 'Creating…' : issued ? 'Create a new code' : 'Create access code'}
          </Button>
        </div>
        {issued ? (
          <CopyableValue
            label="New access code"
            value={issued.code}
            large
            copyLabel="Copy code"
            hint={`Valid until ${formatDateTime(issued.expires_at)}. Shown here until you leave this page.`}
          />
        ) : null}
      </section>

      <section aria-labelledby="requests-heading" className="flex flex-col gap-4">
        <h3 id="requests-heading" className="text-base font-semibold text-foreground">
          Access requests
        </h3>
        {requests.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            No requests are waiting. Requests appear here when a recipient asks for approval.
          </p>
        ) : (
          <ul className="flex flex-col gap-3" aria-label="Pending access requests">
            {requests.map((request) => (
              <li
                key={request.id}
                className="flex flex-col gap-3 rounded-lg border border-border bg-surface p-4 sm:flex-row sm:items-center sm:justify-between"
              >
                <div className="text-sm">
                  <p className="font-medium text-foreground">
                    {request.status === 'approved' ? 'Approved, waiting for the recipient' : 'Waiting for your decision'}
                  </p>
                  <p className="text-muted-foreground">
                    Received {formatDateTime(request.created_at)} · expires {formatDateTime(request.expires_at)}
                  </p>
                </div>
                {request.status === 'pending' ? (
                  <div className="flex gap-2">
                    <Button
                      size="lg"
                      className="h-11 px-4"
                      onClick={() => void decide(request, 'approve')}
                      disabled={decidingId === request.id}
                      aria-label={`Approve request received ${formatDateTime(request.created_at)}`}
                    >
                      Approve
                    </Button>
                    <Button
                      variant="outline"
                      size="lg"
                      className="h-11 px-4"
                      onClick={() => void decide(request, 'reject')}
                      disabled={decidingId === request.id}
                      aria-label={`Reject request received ${formatDateTime(request.created_at)}`}
                    >
                      Reject
                    </Button>
                  </div>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </section>

      {error ? <ErrorAlert error={error} /> : null}
    </div>
  )
}
