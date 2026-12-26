'use client'

import { useEffect, useRef, useState } from 'react'
import { TransferRateMeter } from './transfer-rate'

/**
 * Returns the current transfer speed in bytes per second for a progress value.
 * While active it re-checks every second, so a stalled transfer drops to 0.
 */
export function useTransferRate(bytes: number, active: boolean): number {
  const meterRef = useRef<TransferRateMeter | null>(null)
  const [rate, setRate] = useState(0)
  meterRef.current ??= new TransferRateMeter()

  useEffect(() => {
    const meter = meterRef.current
    if (!meter) return
    if (!active) {
      meter.reset()
      setRate(0)
      return
    }
    const now = Date.now()
    meter.push(bytes, now)
    setRate(meter.rate(now))
  }, [bytes, active])

  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => {
      const meter = meterRef.current
      if (meter) setRate(meter.rate(Date.now()))
    }, 1000)
    return () => window.clearInterval(timer)
  }, [active])

  return rate
}
