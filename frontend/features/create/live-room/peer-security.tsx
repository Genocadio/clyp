'use client'

import { useState } from 'react'
import { ShieldCheck, ShieldAlert } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { SasEmoji } from '@/components/ui/sas-emoji'
import type { PeerSecurity } from './types'

interface PeerSecurityStripProps {
  peerIDs: string[]
  security: Record<string, PeerSecurity>
  label: (participantID: string) => string
  onConfirm: (participantID: string) => void
  /** Whether the emoji are shown. Leave out to let the strip manage it (tap to show, tap to hide). */
  open?: boolean
  onOpenChange?: (open: boolean) => void
}

/**
 * One line per connected peer: the emoji both devices should show (files are
 * sealed end to end, the server only relays ciphertext), or a note that this
 * page cannot encrypt (plain-HTTP local mode). The emoji stay hidden until
 * asked for (tap here or on the members), except after a key change.
 */
export function PeerSecurityStrip({ peerIDs, security, label, onConfirm, open, onOpenChange }: PeerSecurityStripProps) {
  const [ownOpen, setOwnOpen] = useState(false)
  const rows = peerIDs.filter((id) => security[id])
  if (rows.length === 0) return null
  const changed = rows.some((id) => security[id].keyChanged)
  const shown = open ?? ownOpen
  const setShown = (next: boolean) => {
    if (onOpenChange) onOpenChange(next)
    else setOwnOpen(next)
  }
  return (
    // Opens by itself when a key changed: files to that device wait for a check.
    <details
      open={changed || shown}
      onToggle={(event) => {
        const next = event.currentTarget.open
        if (!changed && next !== shown) setShown(next)
      }}
      className="w-full max-w-sm rounded-2xl bg-muted/40 px-3 py-2 text-sm"
    >
      <summary className="flex cursor-pointer list-none flex-wrap items-center justify-center gap-1.5 text-xs text-muted-foreground">
        {changed ? (
          <>
            <ShieldAlert className="size-3.5 text-warning" aria-hidden /> Security emoji changed · compare again
          </>
        ) : rows.every((id) => security[id].encrypted) ? (
          <>
            <ShieldCheck className="size-3.5 text-success" aria-hidden /> End-to-end encrypted
            <span className="sr-only">{shown ? ', security emoji shown' : ', tap to show security emoji'}</span>
          </>
        ) : (
          <>
            <ShieldAlert className="size-3.5 text-warning" aria-hidden /> Not end-to-end encrypted
          </>
        )}
      </summary>
      <ul className="mt-2 flex flex-col gap-3">
        {rows.map((id) => {
          const entry = security[id]
          return (
            <li key={id} className="flex flex-col gap-1">
              <span className="text-xs font-medium">{label(id)}</span>
              {entry.encrypted && entry.sas ? (
                <>
                  <SasEmoji symbols={entry.sas} peerLabel={label(id)} />
                  {entry.keyChanged ? (
                    <div className="flex flex-col gap-1.5 rounded-xl bg-warning/10 p-2">
                      <p className="text-xs">
                        {label(id)} has a new security key (for example, its page was reloaded). Files to and from it
                        wait until you check that it shows these same emoji.
                      </p>
                      <Button type="button" size="sm" variant="outline" className="self-start rounded-full" onClick={() => onConfirm(id)}>
                        Emoji match
                      </Button>
                    </div>
                  ) : null}
                </>
              ) : entry.reason === 'failed' ? (
                <p className="text-xs text-destructive">
                  End-to-end encryption could not be set up with this device, so no files are exchanged with it.
                  Reload the page on both devices.
                </p>
              ) : (
                <p className="text-xs text-muted-foreground">
                  This page was opened over plain HTTP, where browsers cannot encrypt. Files relayed through the server
                  are not end-to-end encrypted. Open the HTTPS address to encrypt them.
                </p>
              )}
            </li>
          )
        })}
      </ul>
    </details>
  )
}
