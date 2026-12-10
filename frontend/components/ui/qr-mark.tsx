import { useMemo, type ReactNode } from 'react'
import QRCode from 'qrcode'

const QUIET_ZONE_MODULES = 2
const FINDER_SIZE = 7
const DOT_RADIUS = 0.46

interface QrMarkProps {
  value: string
  alt: string
  className?: string
  /** Fraction of the code width kept empty at the center, for an embedded mark. */
  knockoutRadius?: number
  centerMark?: ReactNode
  centerMarkSize?: number
}

interface Finder {
  x: number
  y: number
}

function dotPath(cx: number, cy: number): string {
  const r = DOT_RADIUS
  return `M${cx - r} ${cy}a${r} ${r} 0 1 0 ${2 * r} 0a${r} ${r} 0 1 0 ${-2 * r} 0`
}

/**
 * Round dots for data modules, rounded squares for the three corner finders so
 * scanners can still locate the code. Drawn in currentColor, with no card behind it.
 */
export function QrMark({ value, alt, className, knockoutRadius = 0, centerMark, centerMarkSize = 8 }: QrMarkProps) {
  const { count, dots, finders } = useMemo(() => {
    const { modules } = QRCode.create(value, { errorCorrectionLevel: knockoutRadius > 0 ? 'H' : 'M' })
    const size = modules.size
    const center = size / 2
    const knockoutDistance = knockoutRadius * size
    const inFinder = (row: number, col: number) =>
      (row < FINDER_SIZE && col < FINDER_SIZE) ||
      (row < FINDER_SIZE && col >= size - FINDER_SIZE) ||
      (row >= size - FINDER_SIZE && col < FINDER_SIZE)

    let d = ''
    for (let row = 0; row < size; row++) {
      for (let col = 0; col < size; col++) {
        if (!modules.get(row, col) || inFinder(row, col)) continue
        const dx = col + 0.5 - center
        const dy = row + 0.5 - center
        if (dx * dx + dy * dy < knockoutDistance * knockoutDistance) continue
        d += dotPath(col + 0.5, row + 0.5)
      }
    }

    const finderList: Finder[] = [
      { x: 0, y: 0 },
      { x: size - FINDER_SIZE, y: 0 },
      { x: 0, y: size - FINDER_SIZE },
    ]
    return { count: size, dots: d, finders: finderList }
  }, [value, knockoutRadius])

  const total = count + QUIET_ZONE_MODULES * 2
  const origin = -QUIET_ZONE_MODULES
  const markScale = centerMarkSize / 24
  const markOffset = count / 2 - centerMarkSize / 2

  return (
    <svg
      role="img"
      aria-label={alt}
      viewBox={`${origin} ${origin} ${total} ${total}`}
      className={className}
    >
      <path fill="currentColor" d={dots} />
      {finders.map(({ x, y }) => (
        <g key={`${x}-${y}`} fill="none" stroke="currentColor">
          <rect x={x + 0.5} y={y + 0.5} width={FINDER_SIZE - 1} height={FINDER_SIZE - 1} rx={2.25} strokeWidth={1} />
          <rect x={x + 2} y={y + 2} width={3} height={3} rx={1} fill="currentColor" stroke="none" />
        </g>
      ))}
      {centerMark ? (
        <g transform={`translate(${markOffset} ${markOffset}) scale(${markScale})`}>
          {centerMark}
        </g>
      ) : null}
    </svg>
  )
}
