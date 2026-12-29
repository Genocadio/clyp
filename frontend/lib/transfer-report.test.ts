import assert from 'node:assert/strict'
import { formatTransferReport, parseTransferEvent, summarizeTransferEvents } from './transfer-report'

const MB = 1024 * 1024
const line = (extra: Record<string, unknown>) =>
  JSON.stringify({ time: '2026-12-29T10:00:00Z', level: 'INFO', msg: 'transfer_event', source: 'client', ...extra })

assert.deepEqual(parseTransferEvent(line({ event: 'completed', mode: 'webrtc_lan', bytes: 100, duration_ms: 10, hash_ms: 3 })), {
  event: 'completed', mode: 'webrtc_lan', bytes: 100, duration_ms: 10, hash_ms: 3,
})
// docker compose prefixes lines with the service name
assert.equal(parseTransferEvent(`api-1  | ${line({ event: 'received', mode: 'http_relay' })}`)?.event, 'received')
assert.equal(parseTransferEvent(JSON.stringify({ msg: 'transfer_event', source: 'server', event: 'relay_started', mode: 'http_relay' })), null)
assert.equal(parseTransferEvent(JSON.stringify({ msg: 'request', source: 'client' })), null)
assert.equal(parseTransferEvent('not json'), null)
assert.equal(parseTransferEvent(line({ event: 'completed', mode: 'x', bytes: -5 }))?.bytes, undefined)

const events = [
  { event: 'completed', mode: 'webrtc_lan', bytes: 100 * MB, duration_ms: 1000, hash_ms: 50 },
  { event: 'completed', mode: 'webrtc_lan', bytes: 100 * MB, duration_ms: 4000, hash_ms: 70 },
  { event: 'completed', mode: 'webrtc_lan', bytes: 1024, duration_ms: 1 }, // tiny: counted, not timed
  { event: 'received', mode: 'webrtc_lan', bytes: 100 * MB, duration_ms: 1100, write_ms: 200, verify_ms: 80 },
  { event: 'failed', mode: 'http_relay', reason: 'stall' },
  { event: 'failed', mode: 'http_relay', reason: 'stall' },
]
const rows = summarizeTransferEvents(events)
const lan = rows.find((r) => r.mode === 'webrtc_lan' && r.event === 'completed')!
assert.equal(lan.count, 3)
assert.ok(Math.abs(lan.overallMBps - (200 * MB) / 1e6 / 5) < 1e-9)
assert.ok(lan.p10MBps < lan.p90MBps)
assert.equal(lan.medianHashMs, 70)
assert.deepEqual(rows.find((r) => r.mode === 'http_relay')!.reasons, { stall: 2 })
assert.equal(rows.find((r) => r.event === 'received')!.medianWriteMs, 200)
const text = formatTransferReport(rows)
assert.match(text, /webrtc_lan\s+completed\s+3/)
assert.match(text, /stall×2/)
assert.equal(formatTransferReport([]), 'No client transfer_event lines found.')
console.log('transfer-report tests passed')
