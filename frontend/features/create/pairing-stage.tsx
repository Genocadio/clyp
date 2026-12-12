'use client'

import { useRef, useState } from 'react'
import { Link } from 'lucide-react'
import { NearbyOrbit } from '@/components/ui/nearby-orbit'
import { RadarRings } from '@/components/ui/radar'
import { QrMark } from '@/components/ui/qr-mark'
import type { NearbyDevice } from '@/lib/nearby/nearby-context'

const HOTSPOT_KNOCKOUT_RADIUS = 0.16
const LINK_MARK = (
  <>
    <path
      d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="2"
    />
    <path
      d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="2"
    />
  </>
)

interface PairingStageProps {
  onChoose: () => void
  qrValue: string
  roomCode?: string
  nearbyPeers?: NearbyDevice[]
  selfDeviceName?: string | null
  onSelectNearbyPeer?: (peer: NearbyDevice) => void
}

function formatCode(code: string): string {
  return `${code.slice(0, 3)} ${code.slice(3)}`
}

function selectText(node: HTMLElement | null) {
  if (!node) return
  const range = document.createRange()
  range.selectNodeContents(node)
  const selection = window.getSelection()
  selection?.removeAllRanges()
  selection?.addRange(range)
}

export function PairingStage({
  onChoose,
  qrValue,
  roomCode,
  nearbyPeers = [],
  selfDeviceName = null,
  onSelectNearbyPeer,
}: PairingStageProps) {
  const codeRef = useRef<HTMLElement>(null)
  const [copied, setCopied] = useState(false)
  const [copyBlocked, setCopyBlocked] = useState(false)

  async function copyCode() {
    if (!roomCode) return
    try {
      await navigator.clipboard.writeText(roomCode)
      setCopied(true)
      setCopyBlocked(false)
      window.setTimeout(() => setCopied(false), 1800)
    } catch {
      selectText(codeRef.current)
      setCopied(false)
      setCopyBlocked(true)
    }
  }

  return (
    <div className="flex flex-col items-center gap-3 pt-6 md:gap-4 md:pt-4">
      <div className="relative grid size-64 place-items-center md:size-80">
        <button
          type="button"
          onClick={onChoose}
          aria-label="Choose files"
          title="Choose files"
          className="relative grid size-52 place-items-center rounded-full outline-none transition-transform hover:scale-[1.02] focus-visible:ring-2 focus-visible:ring-ring md:size-68"
        >
          <RadarRings />
          <span className="relative grid size-44 place-items-center rounded-full neu-pressed md:size-60">
            {qrValue ? (
              <QrMark
                value={qrValue}
                alt="QR code to enter the pairing code"
                knockoutRadius={HOTSPOT_KNOCKOUT_RADIUS}
                centerMark={LINK_MARK}
                centerMarkSize={8}
                className="size-[70%] animate-pop text-foreground"
              />
            ) : (
              <span aria-hidden className="relative grid size-[70%] place-items-center animate-pulse rounded-2xl bg-muted">
                <Link className="size-8 text-primary" />
              </span>
            )}
          </span>
        </button>

        <NearbyOrbit peers={nearbyPeers} onSelectPeer={onSelectNearbyPeer} />
      </div>

      <button
        type="button"
        onClick={() => void copyCode()}
        disabled={!roomCode}
        aria-label={copied ? 'Pairing code copied' : roomCode ? `Copy pairing code ${roomCode}` : 'Preparing pairing code'}
        title={copyBlocked ? 'Code selected; clipboard access was blocked' : copied ? 'Copied' : 'Tap to copy pairing code'}
        className={`inline-flex flex-col items-center justify-center rounded-3xl bg-background px-6 py-2 transition-[box-shadow,color] focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-wait disabled:opacity-70 ${copied ? 'neu-pressed text-success' : 'neu-raised text-foreground active:neu-pressed'}`}
      >
        <code ref={codeRef} className="font-mono text-2xl leading-tight tabular-nums tracking-[0.2em]">
          {roomCode ? formatCode(roomCode) : '--- ---'}
        </code>
        {selfDeviceName ? (
          <span className="mt-0.5 text-[10px] font-medium leading-none tracking-normal text-muted-foreground">
            {selfDeviceName}
          </span>
        ) : null}
      </button>
      <p role="status" aria-live="polite" className="sr-only">
        {copied ? 'Pairing code copied.' : copyBlocked ? 'Copy blocked. The pairing code is selected.' : ''}
      </p>
    </div>
  )
}
