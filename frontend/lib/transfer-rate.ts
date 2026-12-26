/**
 * Measures transfer speed over a recent time window.
 *
 * An average since the start of a transfer is wrong after a resume (the bytes
 * that were already there count as instant) and after a pause (the idle time
 * drags the speed down). A rolling window reports what the link does now.
 */
export interface RateSample {
  at: number
  bytes: number
}

const DEFAULT_WINDOW_MS = 5_000
/** A window shorter than this gives a noisy number, so no rate is shown yet. */
const MIN_SPAN_MS = 1_000
/** No progress for at least this long means the transfer is stalled: report no speed. */
const STALL_MS = 4_000

export class TransferRateMeter {
  private samples: RateSample[] = []

  constructor(private readonly windowMs = DEFAULT_WINDOW_MS) {}

  /** Records the total bytes moved so far. A lower total than before starts a new measurement. */
  push(bytes: number, at: number): void {
    const last = this.samples[this.samples.length - 1]
    if (last && bytes < last.bytes) this.samples = []
    if (last && bytes === last.bytes && this.samples.length > 1) {
      // Keep the time of the first sample at this total, so a stall is detected.
      return
    }
    this.samples.push({ at, bytes })
    // Keep one sample older than the window, so the window stays fully covered.
    while (this.samples.length > 2 && this.samples[1].at <= at - this.windowMs) {
      this.samples.shift()
    }
  }

  /** Bytes per second over the window, or 0 while there is too little data or the link is stalled. */
  rate(now: number): number {
    if (this.samples.length < 2) return 0
    const first = this.samples[0]
    const last = this.samples[this.samples.length - 1]
    const span = last.at - first.at
    if (span < MIN_SPAN_MS) return 0
    // Progress that arrives in large steps (server upload chunks) is only stalled
    // when it is well past its usual gap between updates.
    const usualGap = span / (this.samples.length - 1)
    if (now - last.at > Math.max(STALL_MS, usualGap * 3)) return 0
    return ((last.bytes - first.bytes) * 1000) / span
  }

  reset(): void {
    this.samples = []
  }
}

/** Seconds left at the given speed, or null when it cannot be estimated. */
export function estimateRemainingSeconds(size: number, bytes: number, bytesPerSecond: number): number | null {
  if (!(bytesPerSecond > 0) || !Number.isFinite(bytesPerSecond)) return null
  return Math.max(0, size - bytes) / bytesPerSecond
}
