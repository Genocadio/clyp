'use client'

import { useEffect, useRef, useState } from 'react'
import { Camera } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Sheet } from '@/components/ui/sheet'

interface DetectedCode {
  rawValue: string
}

export type ScanTarget = { shareId: string } | { roomCode: string }

interface BarcodeDetectorLike {
  detect(source: HTMLVideoElement): Promise<DetectedCode[]>
}

type BarcodeDetectorConstructor = {
  new (options: { formats: string[] }): BarcodeDetectorLike
  getSupportedFormats?: () => Promise<string[]>
}

type ScanStatus = 'starting' | 'scanning' | 'unsupported' | 'blocked' | 'no-camera'

const STATUS_TEXT: Record<ScanStatus, string> = {
  starting: 'Starting camera…',
  scanning: 'Point at the code',
  unsupported: 'Scanning is not available in this browser. Enter the code instead.',
  blocked: 'Camera permission is needed to scan QR codes.',
  'no-camera': 'No camera was found on this device. Enter the code instead.',
}

export async function isQrScanningSupported(): Promise<boolean> {
  if (typeof window === 'undefined') return false
  const Detector = (window as Window & { BarcodeDetector?: BarcodeDetectorConstructor }).BarcodeDetector
  if (!Detector || !navigator.mediaDevices?.getUserMedia) return false
  if (typeof Detector.getSupportedFormats === 'function') {
    try {
      const formats = await Detector.getSupportedFormats()
      return formats.includes('qr_code')
    } catch {
      return false
    }
  }
  return true
}

const SHARE_LINK_PATTERN = /\/s\/(shr_[a-z0-9]{12})(?![a-z0-9])/

export function shareIdFromScan(value: string): string | null {
  return SHARE_LINK_PATTERN.exec(value)?.[1] ?? null
}

export function scanTargetFromValue(value: string): ScanTarget | null {
  const shareId = shareIdFromScan(value)
  if (shareId) return { shareId }
  const directCode = /^\d{6,7}$/.exec(value.trim())?.[0]
  if (directCode) return { roomCode: directCode }
  try {
    const url = new URL(value)
    const roomCode = /^#code=(\d{6,7})$/.exec(url.hash)?.[1]
    return roomCode ? { roomCode } : null
  } catch {
    return null
  }
}

interface QrScannerSheetProps {
  open: boolean
  onClose: () => void
  onScan?: (target: ScanTarget) => void
  /** Takes the raw text of any scanned code; return true to accept it and stop scanning. */
  onScanText?: (text: string) => boolean
  title?: string
}

export function QrScannerSheet({ open, onClose, onScan, onScanText, title = 'Scan QR code' }: QrScannerSheetProps) {
  const videoRef = useRef<HTMLVideoElement>(null)
  const [status, setStatus] = useState<ScanStatus>('starting')
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    if (!open) return

    const Detector = (window as Window & { BarcodeDetector?: BarcodeDetectorConstructor }).BarcodeDetector
    if (!Detector || !navigator.mediaDevices?.getUserMedia) {
      setStatus('unsupported')
      return
    }

    setStatus('starting')
    let stopped = false
    let frame = 0
    let stream: MediaStream | undefined
    const detector = new Detector({ formats: ['qr_code'] })

    const scanFrame = async () => {
      const video = videoRef.current
      if (stopped || !video) return
      try {
        const [first] = await detector.detect(video)
        if (first && onScanText) {
          if (onScanText(first.rawValue)) {
            stopped = true
            return
          }
        } else {
          const target = first ? scanTargetFromValue(first.rawValue) : null
          if (target && onScan) {
            stopped = true
            onScan(target)
            return
          }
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
      .catch((error: unknown) => {
        if (stopped) return
        const name = error instanceof DOMException ? error.name : ''
        if (name === 'NotFoundError' || name === 'DevicesNotFoundError') {
          setStatus('no-camera')
        } else {
          setStatus('blocked')
        }
      })

    return () => {
      stopped = true
      cancelAnimationFrame(frame)
      stream?.getTracks().forEach((track) => track.stop())
    }
  }, [open, onScan, onScanText, attempt])

  return (
    <Sheet open={open} onClose={onClose} title={title}>
      <div className="flex flex-col items-center gap-4">
        <div className="relative aspect-square w-full overflow-hidden rounded-3xl bg-muted">
          <video ref={videoRef} muted playsInline aria-label="Camera preview" className="size-full object-cover" />
          <div aria-hidden className="pointer-events-none absolute inset-8 rounded-3xl border-2 border-primary animate-pulse" />
        </div>
        <p role="status" className="text-center text-sm text-muted-foreground">
          {STATUS_TEXT[status]}
        </p>
        {status === 'blocked' ? (
          <Button
            type="button"
            variant="outline"
            onClick={() => setAttempt((count) => count + 1)}
          >
            <Camera className="mr-1.5 size-4" aria-hidden />
            Allow camera access
          </Button>
        ) : null}
      </div>
    </Sheet>
  )
}
