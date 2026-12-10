'use client'

import { useState } from 'react'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { CheckboxField, SelectField, TextField } from '@/components/ui/field'
import { Panel } from '@/components/ui/panel'
import { ShareStatusBadge } from '@/components/ui/status-badge'
import { useApi } from '@/lib/api/api-context'
import type { Share } from '@/lib/api/types'
import { formatDateTime } from '@/lib/format'
import { LIFETIME_OPTIONS, PIN_PATTERN } from '@/lib/validation'

interface ShareSectionProps {
  shareId: string
  managementKey: string
  share: Share
  onChanged: () => void
}

const STATUS_COPY: Record<Share['status'], string> = {
  pending: 'Add a file or note to start the clock.',
  active: 'Open with a valid code.',
  closed: 'No new content. Existing codes still work.',
  revoked: 'Codes stopped. Delete to remove content.',
  expired: 'Expired.',
}

function Field({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex flex-col gap-1">
      <dt className="text-sm text-muted-foreground">{label}</dt>
      <dd className="font-medium text-foreground">{value}</dd>
    </div>
  )
}

export function ShareSummary({ share }: { share: Share }) {
  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-col gap-3">
        <ShareStatusBadge status={share.status} />
        <p className="text-sm leading-relaxed text-muted-foreground">{STATUS_COPY[share.status]}</p>
      </div>
      <dl className="grid grid-cols-1 gap-5 sm:grid-cols-2">
        <Field label="Created" value={formatDateTime(share.created_at)} />
        <Field label="Lifetime" value={LIFETIME_OPTIONS.find((option) => option.seconds === share.lifetime_seconds)?.label ?? `${share.lifetime_seconds} seconds`} />
        <Field label="Activated" value={share.activated_at ? formatDateTime(share.activated_at) : 'Not yet'} />
        <Field label="Expires" value={formatDateTime(share.expires_at)} />
        {share.upload_deadline ? <Field label="Upload window closes" value={formatDateTime(share.upload_deadline)} /> : null}
        <Field label="PIN" value={share.pin_set ? 'Required' : 'Not set'} />
      </dl>
    </div>
  )
}

export function ShareSettingsForm({ shareId, managementKey, share, onChanged }: ShareSectionProps) {
  const { api } = useApi()
  const [lifetimeSeconds, setLifetimeSeconds] = useState(String(share.lifetime_seconds))
  const [usePin, setUsePin] = useState(share.pin_set)
  const [pin, setPin] = useState('')
  const [pinError, setPinError] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [saved, setSaved] = useState(false)
  const [busy, setBusy] = useState(false)

  async function save() {
    if (usePin && !PIN_PATTERN.test(pin)) {
      setPinError('Enter 4 to 8 digits, or turn off the PIN requirement.')
      return
    }
    setPinError(null)
    setError(null)
    setSaved(false)
    setBusy(true)
    try {
      await api.updateShare(shareId, managementKey, {
        lifetime_seconds: Number(lifetimeSeconds),
        pin: usePin ? pin : null,
      })
      setSaved(true)
      setPin('')
      onChanged()
    } catch (caught) {
      setError(caught)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex flex-col gap-5">
      <SelectField
        id="settings-lifetime"
        label="Lifetime"
        value={lifetimeSeconds}
        onChange={(event) => setLifetimeSeconds(event.currentTarget.value)}
        options={LIFETIME_OPTIONS.map((option) => ({ value: String(option.seconds), label: option.label }))}
        hint="Counts from the first saved file or note."
      />
      <CheckboxField
        id="settings-usePin"
        label="Require a PIN"
        hint="Recipients enter this after the access code."
        checked={usePin}
        onChange={setUsePin}
      />
      {usePin ? (
        <TextField
          id="settings-pin"
          label={share.pin_set ? 'New PIN (4 to 8 digits)' : 'PIN (4 to 8 digits)'}
          inputMode="numeric"
          autoComplete="off"
          maxLength={8}
          value={pin}
          onChange={(event) => setPin(event.currentTarget.value.replace(/\D/g, ''))}
          error={pinError}
          hint={share.pin_set ? 'Enter a new PIN to replace the current one.' : undefined}
        />
      ) : null}
      {error ? <ErrorAlert error={error} /> : null}
      {saved ? (
        <Alert tone="success" role="status">
          Settings saved.
        </Alert>
      ) : null}
      <div>
        <Button size="lg" className="h-11 px-4" onClick={save} disabled={busy}>
          {busy ? 'Saving…' : 'Save settings'}
        </Button>
      </div>
    </div>
  )
}

export function SharePanel({ share, children }: { share: Share; children?: React.ReactNode }) {
  return (
    <Panel title="Status and settings" description="Lifetime and PIN lock after the first upload.">
      <div className="flex flex-col gap-8">
        <ShareSummary share={share} />
        {children}
      </div>
    </Panel>
  )
}
