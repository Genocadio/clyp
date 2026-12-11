'use client'

import { Laptop, Radio, Smartphone, Tablet } from 'lucide-react'
import type { NearbyDevice } from '@/lib/nearby/nearby-context'

const MAX_ORBIT_DEVICES = 8

function DeviceGlyph({ type }: { type: NearbyDevice['device_type'] }) {
  if (type === 'phone') return <Smartphone className="size-4" aria-hidden />
  if (type === 'tablet') return <Tablet className="size-4" aria-hidden />
  return <Laptop className="size-4" aria-hidden />
}

interface NearbyOrbitProps {
  peers: NearbyDevice[]
  onSelectPeer?: (peer: NearbyDevice) => void
  radiusPct?: number
}

export function NearbyOrbit({ peers, onSelectPeer, radiusPct = 47 }: NearbyOrbitProps) {
  const visiblePeers = peers.slice(0, MAX_ORBIT_DEVICES)
  if (visiblePeers.length === 0) return null

  return (
    <div role="group" aria-label="Nearby devices" className="pointer-events-none absolute inset-0">
      {visiblePeers.map((peer, index) => {
        const angle = -Math.PI / 2 + (index * 2 * Math.PI) / visiblePeers.length
        const left = 50 + radiusPct * Math.cos(angle)
        const top = 50 + radiusPct * Math.sin(angle)
        const busy = peer.status === 'busy'
        const inRoom = peer.status === 'in_room'
        return (
          <button
            key={peer.id}
            type="button"
            disabled={busy || !onSelectPeer}
            onClick={() => onSelectPeer?.(peer)}
            aria-label={
              busy
                ? `${peer.name} (busy)`
                : inRoom
                  ? `Join ${peer.name}'s room`
                  : `Pair with ${peer.name}`
            }
            title={
              busy
                ? `${peer.name} · ${peer.browser} (busy)`
                : inRoom
                  ? `${peer.name} · Waiting in a room — tap to join`
                  : `${peer.name} · ${peer.browser} — tap to connect`
            }
            style={{ left: `${left}%`, top: `${top}%` }}
            className={`pointer-events-auto absolute -translate-x-1/2 -translate-y-1/2 flex flex-col items-center gap-0.5 rounded-2xl p-1 outline-none transition-transform focus-visible:ring-2 focus-visible:ring-ring ${
              busy ? 'cursor-not-allowed opacity-45 grayscale' : 'hover:scale-110 active:scale-95'
            }`}
          >
            <span
              className={`relative grid size-10 place-items-center rounded-full bg-background neu-raised ${
                busy ? 'text-muted-foreground' : 'text-primary'
              }`}
            >
              <DeviceGlyph type={peer.device_type} />
              {inRoom ? (
                <span
                  aria-hidden="true"
                  className="absolute -right-1 -bottom-1 grid size-4 place-items-center rounded-full border border-background bg-primary text-primary-foreground shadow-xs"
                >
                  <Radio className="size-2.5" />
                </span>
              ) : (
                <span
                  aria-hidden="true"
                  className={`absolute -right-0.5 -bottom-0.5 size-2.5 rounded-full border-2 border-background ${
                    busy ? 'bg-muted-foreground' : 'bg-success'
                  }`}
                />
              )}
            </span>
            <span className="max-w-16 truncate rounded-full bg-background/90 px-1.5 py-0.5 text-[10px] font-medium leading-none text-foreground shadow-xs">
              {peer.name}
            </span>
          </button>
        )
      })}
    </div>
  )
}
