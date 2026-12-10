'use client'

import { useEffect, useRef, useState } from 'react'
import { Sheet } from '@/components/ui/sheet'

interface DetectedCode {
  rawValue: string
}

export type ScanTarget = { shareId: string } | { roomCode: string }

interface BarcodeDetectorLike {
  detect(source: HTMLVideoElement): Promise<DetectedCode[]>
}

type BarcodeDetectorConstructor = new (options: { formats: string[] }) => BarcodeDetectorLike

type ScanStatus = 'starting' | 'scanning' | 'unsupported' | 'blocked'

const STATUS_TEXT: Record<ScanStatus, string> = {
  starting: 'Starting camera…',
  scanning: 'Point at the code',
  unsupported: 'Scanning is not available in this browser. Enter the code instead.',
  blocked: 'Camera access is blocked. Enter the code instead.',
}

const SHARE_LINK_PATTERN = /\/s\/(shr_[a-z0-9]{12})(?![a-z0-9])/

export function shareIdFromScan(value: string): string | null {
  return SHARE_LINK_PATTERN.exec(value)?.[1] ?? null
}

export function scanTargetFromValue(value: string): ScanTarget | null {
  const shareId = shareIdFromScan(value)
  if (shareId) return { shareId }
  const directCode = /^\d{6}$/.exec(value.trim())?.[0]
  if (directCode) return { roomCode: directCode }
  try {
    const url = new URL(value)
    const roomCode = /^#code=(\d{6})$/.exec(url.hash)?.[1]
    return roomCode ? { roomCode } : null
  } catch {
    return null
  }
}

interface QrScannerSheetProps {
  open: boolean
  onClose: () => void
  onScan: (target: ScanTarget) => void
}

export function QrScannerSheet({ open, onClose, onScan }: QrScannerSheetProps) {
  const videoRef = useRef<HTMLVideoElement>(null)
  const [status, setStatus] = useState<ScanStatus>('starting')

  useEffect(() => {
    if (!open) return

    const Detector = (window as Window & { BarcodeDetector?: BarcodeDetectorConstructor }).BarcodeDetector
    if (!Detector || !navigator.mediaDevices?.getUserMedia) {
      setStatus('unsupported')
      return
    }

    let stopped = false
    let frame = 0
    let stream: MediaStream | undefined
    const detector = new Detector({ formats: ['qr_code'] })

    const scanFrame = async () => {
      const video = videoRef.current
      if (stopped || !video) return
      try {
        const [first] = await detector.detect(video)
        const target = first ? scanTargetFromValue(first.rawValue) : null
        if (target) {
          stopped = true
          onScan(target)
          return
        }
      } catch {
        // A frame that fails to decode is skipped; the next frame is tried.
      }
      frame = requestAnimationFrame(() => void scanFrame())
    }

    navigator.mediaDevices
      .getUserMedia({ video: { facingMode: 'environment' } })
      .then(async (media) => {
        if (stopped) {
          media.getTracks().forEach((track) => track.stop())
          return
        }
        stream = media
        const video = videoRef.current
        if (!video) return
        video.srcObject = media
        await video.play()
        setStatus('scanning')
        void scanFrame()
      })
      .catch(() => {
        if (!stopped) setStatus('blocked')
      })

    return () => {
      stopped = true
      cancelAnimationFrame(frame)
      stream?.getTracks().forEach((track) => track.stop())
    }
  }, [open, onScan])

  return (
    <Sheet open={open} onClose={onClose} title="Scan QR code">
      <div className="flex flex-col gap-4">
        <div className="relative aspect-square overflow-hidden rounded-3xl bg-muted">
          <video ref={videoRef} muted playsInline aria-label="Camera preview" className="size-full object-cover" />
          <div aria-hidden className="pointer-events-none absolute inset-8 rounded-3xl border-2 border-primary animate-pulse" />
        </div>
        <p role="status" className="text-center text-sm text-muted-foreground">
          {STATUS_TEXT[status]}
        </p>
      </div>
    </Sheet>
  )
}
