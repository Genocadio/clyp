'use client'

import { useCallback, useRef, useState } from 'react'
import { Camera, Check, Copy, Download, FileUp, RotateCcw, Wifi } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { QrCode } from '@/components/ui/qr-code'
import { SasEmoji } from '@/components/ui/sas-emoji'
import { QrScannerSheet } from '@/features/access/qr-scanner-sheet'
import { formatBytes, formatEta, formatPercent, formatSpeed, shortenFileName } from '@/lib/format'
import { isSignalText } from '@/lib/offline-signal'
import { estimateRemainingSeconds } from '@/lib/transfer-rate'
import { useTransferRate } from '@/lib/use-transfer-rate'
import { useOfflinePeer, type OfflineIncoming, type OfflineOutgoing } from './use-offline-peer'

function CodeCard({ code, caption }: { code: string; caption: string }) {
  const [copied, setCopied] = useState(false)
  const canCopy = typeof navigator !== 'undefined' && Boolean(navigator.clipboard?.writeText)
  return (
    <div className="flex flex-col items-center gap-3">
      <div className="rounded-3xl bg-[#f5f8f7] p-3">
        <QrCode value={code} alt={caption} size={280} level="L" />
      </div>
      <p className="text-center text-sm text-muted-foreground">{caption}</p>
      {canCopy ? (
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => {
            void navigator.clipboard.writeText(code).then(() => {
              setCopied(true)
              window.setTimeout(() => setCopied(false), 2000)
            })
          }}
        >
          {copied ? <Check aria-hidden /> : <Copy aria-hidden />}
          {copied ? 'Copied' : 'Copy code instead'}
        </Button>
      ) : null}
    </div>
  )
}

/** Scan with the camera, or paste the code (desktop without camera, plain-HTTP pages). */
function CodeInput({ label, onCode }: { label: string; onCode: (text: string) => Promise<string | null> | void }) {
  const [scanning, setScanning] = useState(false)
  const [text, setText] = useState('')
  const [error, setError] = useState<string | null>(null)
  const busy = useRef(false)

  const submit = useCallback(async (value: string) => {
    if (busy.current) return
    busy.current = true
    setError(null)
    try {
      const message = await onCode(value)
      if (message) setError(message)
    } finally {
      busy.current = false
    }
  }, [onCode])

  const onScanText = useCallback((value: string) => {
    if (!isSignalText(value)) return false
    setScanning(false)
    void submit(value)
    return true
  }, [submit])

  return (
    <div className="flex flex-col gap-3">
      <Button type="button" size="lg" className="h-12 rounded-2xl" onClick={() => setScanning(true)}>
        <Camera aria-hidden />
        {label}
      </Button>
      <form
        className="flex flex-col gap-2"
        onSubmit={(event) => {
          event.preventDefault()
          if (text.trim()) void submit(text)
        }}
      >
        <label className="text-xs text-muted-foreground" htmlFor="offline-code">
          No camera? Paste the code copied on the other device:
        </label>
        <textarea
          id="offline-code"
          value={text}
          onChange={(event) => setText(event.target.value)}
          rows={3}
          spellCheck={false}
          className="w-full resize-none rounded-2xl bg-surface p-3 font-mono text-xs text-foreground"
          placeholder="CLYP1…"
        />
        <Button type="submit" variant="outline" size="sm" disabled={!text.trim()}>
          Use pasted code
        </Button>
      </form>
      {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : null}
      <QrScannerSheet open={scanning} onClose={() => setScanning(false)} onScanText={onScanText} title={label} />
    </div>
  )
}

function OutgoingRow({ item }: { item: OfflineOutgoing }) {
  const active = item.status === 'sending'
  const speed = useTransferRate(item.sent, active)
  const remaining = active ? estimateRemainingSeconds(item.size, item.sent, speed) : null
  const label: Record<OfflineOutgoing['status'], string> = {
    queued: 'Waiting',
    sending: 'Sending',
    verifying: 'Verifying',
    sent: 'Sent',
    failed: item.size > 0 && item.sent === 0 ? 'Not sent (too large or disconnected)' : 'Failed',
  }
  return (
    <li className="flex flex-col gap-1 rounded-2xl bg-surface p-3">
      <div className="flex items-center justify-between gap-2 text-sm">
        <span className="truncate font-medium" title={item.name}>{shortenFileName(item.name)}</span>
        <span className="shrink-0 text-xs text-muted-foreground">{formatBytes(item.size)}</span>
      </div>
      <p className="text-xs text-muted-foreground">
        {label[item.status]}
        {remaining !== null ? ` · ${formatSpeed(speed)} · ${formatEta(remaining)} left` : ''}
      </p>
      {active ? <progress className="h-1 w-full accent-primary" value={item.sent} max={Math.max(item.size, 1)} /> : null}
    </li>
  )
}

function IncomingRow({ item }: { item: OfflineIncoming }) {
  const active = item.status === 'receiving'
  const speed = useTransferRate(item.received, active)
  const remaining = active ? estimateRemainingSeconds(item.size, item.received, speed) : null
  const save = () => {
    if (!item.blob) return
    const url = URL.createObjectURL(item.blob)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = item.name
    anchor.click()
    window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
  }
  return (
    <li className="flex items-center gap-3 rounded-2xl bg-surface p-3">
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-medium" title={item.name}>{shortenFileName(item.name)}</p>
        <p className="text-xs text-muted-foreground">
          {formatBytes(item.size)} ·{' '}
          {item.status === 'receiving'
            ? `${formatPercent(item.received, item.size)}%${remaining !== null ? ` · ${formatSpeed(speed)} · ${formatEta(remaining)} left` : ''}`
            : item.status === 'verifying'
              ? 'Verifying'
              : item.status === 'received'
                ? 'Received and verified'
                : 'Failed'}
        </p>
      </div>
      {item.status === 'received' ? (
        <Button type="button" size="icon-lg" className="size-11 rounded-full" onClick={save} aria-label={`Save ${item.name}`} title="Save">
          <Download className="size-5" aria-hidden />
        </Button>
      ) : null}
    </li>
  )
}

export function OfflineTransfer() {
  const { state, host, join, acceptAnswer, sendFiles, reset } = useOfflinePeer()
  const filesInput = useRef<HTMLInputElement>(null)
  // Stable, so the scanner does not restart its camera on every render.
  const onJoinCode = useCallback((text: string) => {
    void join(text)
  }, [join])
  const supported = typeof window === 'undefined' || typeof RTCPeerConnection === 'function'

  if (!supported) {
    return <p className="text-sm text-muted-foreground">This browser does not support direct connections.</p>
  }

  return (
    <div className="flex flex-col gap-5">
      {state.phase === 'idle' ? (
        <>
          <p className="text-sm leading-relaxed text-muted-foreground">
            Connect two devices on the same Wi-Fi or phone hotspot without internet or a server. One device shows a
            code, the other scans it and shows its own code back.
          </p>
          <div className="grid gap-3 sm:grid-cols-2">
            <Button type="button" size="lg" className="h-12 rounded-2xl" onClick={() => void host()}>
              <Wifi aria-hidden />
              Start (show my code)
            </Button>
            <CodeInput label="Join (scan a code)" onCode={onJoinCode} />
          </div>
        </>
      ) : null}

      {state.phase === 'preparing' ? (
        <p role="status" className="text-center text-sm text-muted-foreground">Finding this device on the network…</p>
      ) : null}

      {state.phase === 'show-offer' ? (
        <>
          <CodeCard code={state.code} caption="1. On the other device, open this page, choose Join and scan this code." />
          <p className="text-center text-sm text-muted-foreground">2. Then scan the code it shows:</p>
          <CodeInput label="Scan the other device's code" onCode={acceptAnswer} />
        </>
      ) : null}

      {state.phase === 'show-answer' ? (
        <CodeCard code={state.code} caption="Now scan this code with the first device. This connects automatically." />
      ) : null}

      {state.phase === 'connecting' ? (
        <p role="status" className="text-center text-sm text-muted-foreground">Connecting…</p>
      ) : null}

      {state.phase === 'connected' ? (
        <>
          <p role="status" className="flex items-center gap-2 text-sm font-medium text-success">
            <Check className="size-4" aria-hidden /> Connected directly over the local network
          </p>
          {state.sas ? <SasEmoji symbols={state.sas} /> : null}
          <input
            ref={filesInput}
            type="file"
            multiple
            className="sr-only"
            onChange={(event) => {
              const list = Array.from(event.currentTarget.files ?? [])
              event.currentTarget.value = ''
              if (list.length > 0) sendFiles(list)
            }}
          />
          <Button type="button" size="lg" className="h-12 rounded-2xl" onClick={() => filesInput.current?.click()}>
            <FileUp aria-hidden />
            Send files
          </Button>
        </>
      ) : null}

      {state.phase === 'failed' ? (
        <p role="alert" className="text-sm text-destructive">{state.error}</p>
      ) : null}

      {state.outgoing.length > 0 ? (
        <section aria-label="Sent files" className="flex flex-col gap-2">
          <h2 className="text-sm font-semibold">Sent</h2>
          <ul className="flex flex-col gap-2">{state.outgoing.map((item) => <OutgoingRow key={item.id} item={item} />)}</ul>
        </section>
      ) : null}

      {state.incoming.length > 0 ? (
        <section aria-label="Received files" className="flex flex-col gap-2">
          <h2 className="text-sm font-semibold">Received</h2>
          <ul className="flex flex-col gap-2">{state.incoming.map((item) => <IncomingRow key={item.id} item={item} />)}</ul>
        </section>
      ) : null}

      {state.phase !== 'idle' ? (
        <Button type="button" variant="ghost" size="sm" className="self-center" onClick={reset}>
          <RotateCcw aria-hidden />
          Start over
        </Button>
      ) : null}
    </div>
  )
}
