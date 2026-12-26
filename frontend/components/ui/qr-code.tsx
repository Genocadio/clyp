'use client'

import useSWR from 'swr'
import QRCode from 'qrcode'

interface QrCodeProps {
  value: string
  alt: string
  size?: number
  /** Error correction; long codes (offline connection codes) scan better at 'L'. */
  level?: 'L' | 'M' | 'Q' | 'H'
}

/** Dark modules on a light card so the code scans reliably in dark mode. */
export function QrCode({ value, alt, size = 208, level = 'M' }: QrCodeProps) {
  const { data, error } = useSWR(['qr-code', value, size, level] as const, ([, text, pixels, ecl]) =>
    QRCode.toDataURL(text, {
      errorCorrectionLevel: ecl,
      margin: 0,
      width: pixels,
      color: { dark: '#0a0e13', light: '#f5f8f7' },
    }),
  )

  if (error) {
    return (
      <div role="img" aria-label="QR code unavailable" style={{ width: size, height: size }} className="grid place-items-center rounded-2xl bg-muted text-sm text-muted-foreground">
        Unavailable
      </div>
    )
  }
  if (!data) {
    return <div aria-hidden style={{ width: size, height: size }} className="animate-pulse rounded-2xl bg-muted" />
  }
  return <img src={data} alt={alt} width={size} height={size} className="block rounded-2xl animate-pop" />
}
