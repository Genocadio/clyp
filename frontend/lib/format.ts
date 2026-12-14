const UNITS = ['KB', 'MB', 'GB'] as const

export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < UNITS.length - 1) {
    value /= 1024
    unit += 1
  }
  return `${new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 }).format(value)} ${UNITS[unit]}`
}

export function formatSpeed(bytesPerSecond: number): string {
  if (!Number.isFinite(bytesPerSecond) || bytesPerSecond <= 0) return '0 B/s'
  return `${formatBytes(Math.round(bytesPerSecond))}/s`
}

export function formatEta(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '0s'
  const whole = Math.ceil(seconds)
  if (whole < 60) return `${whole}s`
  const minutes = Math.floor(whole / 60)
  if (minutes < 60) return `${minutes}m ${whole % 60}s`
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`
}

export function shortenFileName(name: string, maxLength = 34): string {
  if (name.length <= maxLength || maxLength < 8) return name

  const extensionIndex = name.lastIndexOf('.')
  const candidateExtension = extensionIndex > 0 && name.length - extensionIndex <= 12
    ? name.slice(extensionIndex)
    : ''
  const extension = candidateExtension.length <= maxLength - 4 ? candidateExtension : ''
  const stem = extension ? name.slice(0, extensionIndex) : name
  const visibleStemLength = maxLength - extension.length - 1
  const startLength = Math.ceil(visibleStemLength / 2)
  const endLength = Math.floor(visibleStemLength / 2)

  return `${stem.slice(0, startLength)}…${stem.slice(-endLength)}${extension}`
}

const DATE_TIME_FORMAT: Intl.DateTimeFormatOptions = {
  year: 'numeric',
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
  timeZoneName: 'short',
}

export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return 'Not set'
  return new Intl.DateTimeFormat(undefined, DATE_TIME_FORMAT).format(new Date(iso))
}

export function formatRemainingTime(expiresAt: string, now: number): string {
  const remainingMs = Date.parse(expiresAt) - now
  if (!Number.isFinite(remainingMs) || remainingMs <= 0) return 'Expired'
  if (remainingMs >= 24 * 60 * 60 * 1000) {
    const days = Math.ceil(remainingMs / (24 * 60 * 60 * 1000))
    return `${days} day${days === 1 ? '' : 's'} left`
  }
  if (remainingMs >= 60 * 60 * 1000) {
    const hours = Math.ceil(remainingMs / (60 * 60 * 1000))
    return `${hours} hour${hours === 1 ? '' : 's'} left`
  }
  const minutes = Math.ceil(remainingMs / (60 * 1000))
  return minutes < 1 ? 'Less than a minute left' : `${minutes} minute${minutes === 1 ? '' : 's'} left`
}

export function formatShortDateTime(iso: string | null | undefined): string {
  if (!iso) return ''
  return new Intl.DateTimeFormat(undefined, {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  }).format(new Date(iso))
}

export function formatPercent(done: number, total: number): number {
  if (total <= 0) return 0
  return Math.min(100, Math.round((done / total) * 100))
}
