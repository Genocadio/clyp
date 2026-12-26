'use client'

import { useEffect, useRef, useState } from 'react'
import { Camera } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Sheet } from '@/components/ui/sheet'
import { extractShareKeyFromHash } from '@/lib/share-e2ee'

interface DetectedCode {
  rawValue: string
}

export type ScanTarget = { shareId: string; shareKey?: string } | { roomCode: string }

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

const FALLBACK_MAX_SCAN_DIM = 640
const FALLBACK_SCAN_INTERVAL_MS = 100

async function createNativeDetector(): Promise<BarcodeDetectorLike | null> {
  const Detector = (window as Window & { BarcodeDetector?: BarcodeDetectorConstructor }).BarcodeDetector
  if (!Detector) return null
  if (typeof Detector.getSupportedFormats === 'function') {
    try {
      const formats = await Detector.getSupportedFormats()
      if (!formats.includes('qr_code')) return null
    } catch {
      return null
    }
  }
  try {
    return new Detector({ formats: ['qr_code'] })
  } catch {
    return null
  }
}

export async function isQrScanningSupported(): Promise<boolean> {
  if (typeof window === 'undefined') return false
  return typeof navigator.mediaDevices?.getUserMedia === 'function'
}

const SHARE_LINK_PATTERN = /\/s\/(shr_[a-z0-9]{12,32})(?![a-z0-9])/

export function shareIdFromScan(value: string): string | null {
  return SHARE_LINK_PATTERN.exec(value)?.[1] ?? null
}

export function scanTargetFromValue(value: string): ScanTarget | null {
  const shareId = shareIdFromScan(value)
  if (shareId) {
    let shareKey: string | undefined
    try {
      shareKey = extractShareKeyFromHash(new URL(value).hash)
    } catch {
      const hashAt = value.indexOf('#')
      if (hashAt >= 0) shareKey = extractShareKeyFromHash(value.slice(hashAt))
    }
    return shareKey ? { shareId, shareKey } : { shareId }
  }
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

    if (!navigator.mediaDevices?.getUserMedia) {
      setStatus('unsupported')
      return
    }

    setStatus('starting')
    let stopped = false
    let frame = 0
    let timer = 0
    let stream: MediaStream | undefined

    const handleRawValue = (rawValue: string): boolean => {
      if (onScanText) {
        if (onScanText(rawValue)) {
          stopped = true
          return true
        }
        return false
      }
      const target = scanTargetFromValue(rawValue)
      if (target && onScan) {
        stopped = true
        onScan(target)
        return true
      }
      return false
    }

    const startScanner = async () => {
      try {
        const nativeDetector = await createNativeDetector()
        // Lazily load pure-JS QR decoder only on browsers without BarcodeDetector (iOS Safari, Firefox).
        const jsQR = nativeDetector ? null : (await import('jsqr')).default
        if (stopped) return

        const media = await navigator.mediaDevices.getUserMedia({ video: { facingMode: 'environment' } })
        if (stopped) {
          media.getTracks().forEach((track) => track.stop())
          return
        }
        stream = media
        const video = videoRef.current
        if (!video) return
        video.srcObject = media
        await video.play()
        if (stopped) return
        setStatus('scanning')

        if (nativeDetector) {
          const scanNative = async () => {
            const current = videoRef.current
            if (stopped || !current) return
            try {
              const [first] = await nativeDetector.detect(current)
              if (first && handleRawValue(first.rawValue)) return
            } catch {
              // Skip unreadable frame; next frame will retry.
            }
            frame = requestAnimationFrame(() => void scanNative())
          }
          void scanNative()
          return
        }

        if (!jsQR) {
          setStatus('unsupported')
          return
        }

        const canvas = document.createElement('canvas')
        const ctx = canvas.getContext('2d', { willReadFrequently: true })
        if (!ctx) {
          setStatus('unsupported')
          return
        }

        const scanFallback = () => {
          const current = videoRef.current
          if (stopped || !current) return
          if (current.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA && current.videoWidth > 0 && current.videoHeight > 0) {
            const scale = Math.min(1, FALLBACK_MAX_SCAN_DIM / Math.max(current.videoWidth, current.videoHeight))
            const width = Math.max(1, Math.round(current.videoWidth * scale))
            const height = Math.max(1, Math.round(current.videoHeight * scale))
            if (canvas.width !== width || canvas.height !== height) {
              canvas.width = width
              canvas.height = height
            }
            ctx.drawImage(current, 0, 0, width, height)
            try {
              const image = ctx.getImageData(0, 0, width, height)
              const decoded = jsQR(image.data, width, height, { inversionAttempts: 'dontInvert' })
              if (decoded?.data && handleRawValue(decoded.data)) return
            } catch {
              // Skip unreadable frame.
            }
          }
          timer = window.setTimeout(() => {
            frame = requestAnimationFrame(scanFallback)
          }, FALLBACK_SCAN_INTERVAL_MS)
        }
        frame = requestAnimationFrame(scanFallback)
      } catch (error: unknown) {
        if (stopped) return
        const name = error instanceof DOMException ? error.name : ''
        if (name === 'NotFoundError' || name === 'DevicesNotFoundError') {
          setStatus('no-camera')
        } else {
          setStatus('blocked')
        }
      }
    }

    void startScanner()

    return () => {
      stopped = true
      cancelAnimationFrame(frame)
      window.clearTimeout(timer)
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
