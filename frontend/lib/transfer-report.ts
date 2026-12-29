/**
 * Summarizes the server's `transfer_event` log lines (slog JSON) by route, so
 * real transfers can be compared before any setting is tuned. Sender
 * "completed" lines give send speed; receiver "received" lines give the time
 * to stored, storage-write and verify time.
 */
export interface TransferEventLine {
  event: string
  mode: string
  bytes?: number
  duration_ms?: number
  mb_per_sec?: number
  hash_ms?: number
  verify_ms?: number
  write_ms?: number
  device?: string
  reason?: string
}

export interface RouteSummary {
  mode: string
  event: string
  count: number
  bytes: number
  /** MB/s over all bytes and time together, then the per-transfer spread. */
  overallMBps: number
  p50MBps: number
  p10MBps: number
  p90MBps: number
  medianHashMs?: number
  medianVerifyMs?: number
  medianWriteMs?: number
  reasons: Record<string, number>
}

/** Parses one log line; anything that is not a client transfer_event gives null. */
export function parseTransferEvent(line: string): TransferEventLine | null {
  const start = line.indexOf('{')
  if (start < 0) return null
  let record: Record<string, unknown>
  try {
    record = JSON.parse(line.slice(start)) as Record<string, unknown>
  } catch {
    return null
  }
  if (record.msg !== 'transfer_event' || record.source !== 'client') return null
  if (typeof record.event !== 'string' || typeof record.mode !== 'string') return null
  const out: TransferEventLine = { event: record.event, mode: record.mode }
  for (const key of ['bytes', 'duration_ms', 'mb_per_sec', 'hash_ms', 'verify_ms', 'write_ms'] as const) {
    const value = record[key]
    if (typeof value === 'number' && Number.isFinite(value) && value >= 0) out[key] = value
  }
  if (typeof record.device === 'string') out.device = record.device
  if (typeof record.reason === 'string') out.reason = record.reason
  return out
}

function quantile(sorted: number[], q: number): number {
  if (sorted.length === 0) return 0
  const index = Math.min(sorted.length - 1, Math.max(0, Math.round(q * (sorted.length - 1))))
  return sorted[index]
}

function median(values: number[]): number | undefined {
  if (values.length === 0) return undefined
  return quantile([...values].sort((a, b) => a - b), 0.5)
}

/**
 * Groups events by route and event. Transfers smaller than `minBytes` are left
 * out of speed figures: on tiny files set-up time, not the link, dominates.
 */
export function summarizeTransferEvents(events: TransferEventLine[], minBytes = 8 * 1024 * 1024): RouteSummary[] {
  const groups = new Map<string, TransferEventLine[]>()
  for (const event of events) {
    const key = `${event.mode}\u0000${event.event}`
    const list = groups.get(key) ?? []
    list.push(event)
    groups.set(key, list)
  }
  const out: RouteSummary[] = []
  for (const [key, list] of groups) {
    const [mode, event] = key.split('\u0000')
    const timed = list.filter((e) => (e.bytes ?? 0) >= minBytes && (e.duration_ms ?? 0) > 0)
    const speeds = timed.map((e) => (e.bytes! / 1e6) / (e.duration_ms! / 1000)).sort((a, b) => a - b)
    const totalBytes = timed.reduce((sum, e) => sum + e.bytes!, 0)
    const totalMs = timed.reduce((sum, e) => sum + e.duration_ms!, 0)
    const reasons: Record<string, number> = {}
    for (const e of list) if (e.reason) reasons[e.reason] = (reasons[e.reason] ?? 0) + 1
    out.push({
      mode,
      event,
      count: list.length,
      bytes: list.reduce((sum, e) => sum + (e.bytes ?? 0), 0),
      overallMBps: totalMs > 0 ? totalBytes / 1e6 / (totalMs / 1000) : 0,
      p50MBps: quantile(speeds, 0.5),
      p10MBps: quantile(speeds, 0.1),
      p90MBps: quantile(speeds, 0.9),
      medianHashMs: median(list.flatMap((e) => (e.hash_ms !== undefined ? [e.hash_ms] : []))),
      medianVerifyMs: median(list.flatMap((e) => (e.verify_ms !== undefined ? [e.verify_ms] : []))),
      medianWriteMs: median(list.flatMap((e) => (e.write_ms !== undefined ? [e.write_ms] : []))),
      reasons,
    })
  }
  return out.sort((a, b) => a.mode.localeCompare(b.mode) || a.event.localeCompare(b.event))
}

/** A plain-text table for a terminal. */
export function formatTransferReport(rows: RouteSummary[]): string {
  if (rows.length === 0) return 'No client transfer_event lines found.'
  const header = ['route', 'event', 'n', 'GB', 'MB/s all', 'p10', 'p50', 'p90', 'hash ms', 'verify ms', 'write ms']
  const fmt = (n: number | undefined, digits = 1) => (n === undefined ? '-' : n.toFixed(digits))
  const body = rows.map((r) => [
    r.mode,
    r.event,
    String(r.count),
    fmt(r.bytes / 1e9, 2),
    fmt(r.overallMBps),
    fmt(r.p10MBps),
    fmt(r.p50MBps),
    fmt(r.p90MBps),
    fmt(r.medianHashMs, 0),
    fmt(r.medianVerifyMs, 0),
    fmt(r.medianWriteMs, 0),
  ])
  const widths = header.map((h, i) => Math.max(h.length, ...body.map((row) => row[i].length)))
  const line = (cells: string[]) => cells.map((c, i) => c.padEnd(widths[i])).join('  ').trimEnd()
  const reasons = rows
    .filter((r) => Object.keys(r.reasons).length > 0)
    .map((r) => `${r.mode} ${r.event}: ${Object.entries(r.reasons).map(([k, v]) => `${k}×${v}`).join(', ')}`)
  return [line(header), ...body.map(line), ...(reasons.length ? ['', 'Reasons:', ...reasons] : [])].join('\n')
}
