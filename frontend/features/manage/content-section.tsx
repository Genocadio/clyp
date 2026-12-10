'use client'

import { useState, type FormEvent } from 'react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { TextAreaField, TextField } from '@/components/ui/field'
import { useApi } from '@/lib/api/api-context'
import type { Item, Share } from '@/lib/api/types'
import { formatBytes, formatDateTime } from '@/lib/format'
import { MAX_TEXT_BYTES, utf8ByteLength, validateFileName } from '@/lib/validation'

interface ContentSectionProps {
  shareId: string
  managementKey: string
  share: Share
  items: Item[]
  onChanged: () => void
}

export function ContentList({ items }: { items: Item[] }) {
  if (items.length === 0) {
    return <p className="text-sm text-muted-foreground">Nothing has been saved to this share yet.</p>
  }
  return (
    <ul className="flex flex-col divide-y divide-border rounded-lg border border-border" aria-label="Saved items">
      {items.map((item) => (
        <li key={item.id} className="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="min-w-0">
            <p className="truncate font-medium text-foreground" title={item.name}>
              {item.name}
            </p>
            <p className="text-sm text-muted-foreground">
              {item.kind === 'text' ? 'Text note' : 'File'} · {formatBytes(item.size)}
            </p>
          </div>
          <time className="text-sm text-muted-foreground" dateTime={item.created_at}>
            {formatDateTime(item.created_at)}
          </time>
        </li>
      ))}
    </ul>
  )
}

export function AddNoteForm({ shareId, managementKey, share, onChanged }: Omit<ContentSectionProps, 'items'>) {
  const { api } = useApi()
  const [name, setName] = useState('')
  const [text, setText] = useState('')
  const [nameError, setNameError] = useState<string | null>(null)
  const [textError, setTextError] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const canAdd = share.status === 'pending' || share.status === 'active'

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const nextNameError = validateFileName(name || 'Note')
    const nextTextError =
      text.trim().length === 0
        ? 'Write a note before saving.'
        : utf8ByteLength(text) > MAX_TEXT_BYTES
          ? 'Notes can be up to 100,000 bytes.'
          : null
    setNameError(nextNameError)
    setTextError(nextTextError)
    if (nextNameError || nextTextError) return

    setError(null)
    setBusy(true)
    try {
      await api.addTextItem(shareId, managementKey, { name: name.trim() || 'Note', text })
      setName('')
      setText('')
      onChanged()
    } catch (caught) {
      setError(caught)
    } finally {
      setBusy(false)
    }
  }

  if (!canAdd) {
    return <p className="text-sm text-muted-foreground">Notes cannot be added to a {share.status} share.</p>
  }

  return (
    <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-4">
      <TextField
        id="manage-note-name"
        label="Note name"
        value={name}
        maxLength={255}
        onChange={(event) => setName(event.currentTarget.value)}
        error={nameError}
        placeholder="Note"
      />
      <TextAreaField
        id="manage-note-text"
        label="Note text"
        value={text}
        onChange={(event) => setText(event.currentTarget.value)}
        error={textError}
      />
      {error ? <ErrorAlert error={error} /> : null}
      <div>
        <Button type="submit" variant="outline" size="lg" className="h-11 px-4" disabled={busy}>
          {busy ? 'Saving…' : 'Save note'}
        </Button>
      </div>
    </form>
  )
}
