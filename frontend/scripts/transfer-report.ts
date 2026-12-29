/**
 * Summarizes real transfers from the server's JSON logs, by route.
 *
 *   docker compose logs api | bun scripts/transfer-report.ts
 *   bun scripts/transfer-report.ts server.log [--min-mb 8] [--json]
 */
import { createReadStream } from 'node:fs'
import { createInterface } from 'node:readline'
import { formatTransferReport, parseTransferEvent, summarizeTransferEvents, type TransferEventLine } from '../lib/transfer-report'

const args = process.argv.slice(2)
const json = args.includes('--json')
const minIndex = args.indexOf('--min-mb')
const minMB = minIndex >= 0 ? Number(args[minIndex + 1]) : 8
const file = args.find((arg, i) => !arg.startsWith('--') && (minIndex < 0 || i !== minIndex + 1))
if (!Number.isFinite(minMB) || minMB < 0) {
  console.error('--min-mb needs a number')
  process.exit(2)
}

const events: TransferEventLine[] = []
const lines = createInterface({ input: file ? createReadStream(file) : process.stdin, crlfDelay: Infinity })
lines.on('line', (line) => {
  const event = parseTransferEvent(line)
  if (event) events.push(event)
})
lines.on('close', () => {
  const rows = summarizeTransferEvents(events, minMB * 1024 * 1024)
  console.log(json ? JSON.stringify(rows, null, 2) : formatTransferReport(rows))
})
