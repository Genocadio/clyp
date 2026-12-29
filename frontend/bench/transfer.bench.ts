/**
 * Real-browser transfer benchmark, by route. Opt-in only (bench/README.md).
 *
 * Each run opens two isolated Chromium profiles, pairs them in a live room,
 * sends one generated file and records:
 *   - the route actually used (from the app's own telemetry),
 *   - sender send time and MB/s (hashing excluded) and hash time,
 *   - receiver time to stored, storage-write time and verify time,
 *   - wall-clock time from choosing the file to "Sent", and
 *   - main-thread CPU busy time of both pages (Chrome DevTools metrics).
 * The "upload" route converts the received transfer into a share link and
 * times the link-share upload (PATCH /v1/uploads) on its own.
 */
import { createWriteStream } from 'node:fs'
import { link, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { randomBytes } from 'node:crypto'
import { expect, test, type Browser, type BrowserContext, type Page } from '@playwright/test'

type Route = 'lan' | 'relay' | 'turn' | 'upload'
const ROUTES = new Set<Route>(['lan', 'relay', 'turn', 'upload'])

const baseURL = process.env.CLYP_BASE_URL ?? 'http://127.0.0.1:18082'
const base = new URL(baseURL)
const appBasePath = base.pathname.replace(/\/+$/, '')
const sizeMB = Number(process.env.BENCH_MB ?? 256)
const runs = Number(process.env.BENCH_RUNS ?? 1)
const routes = (process.env.BENCH_ROUTES ?? 'lan,relay,upload')
  .split(',')
  .map((r) => r.trim())
  .filter(Boolean) as Route[]
const LOCAL_HOSTS = new Set(['localhost', '127.0.0.1', '[::1]', '::1'])

interface Telemetry {
  event: string
  mode: string
  bytes?: number
  duration_ms?: number
  hash_ms?: number
  verify_ms?: number
  write_ms?: number
  channels?: number
  chunk_bytes?: number
  reason?: string
}

interface BenchResult {
  route: Route
  run: number
  sizeMB: number
  actualMode: string
  sendMBps?: number
  hashMs?: number
  channels?: number
  chunkBytes?: number
  storedMBps?: number
  writeMs?: number
  verifyMs?: number
  wallMBps: number
  senderCpuPct: number
  receiverCpuPct: number
  uploadMBps?: number
  uploadParts?: number
  note?: string
}

declare global {
  interface Window {
    __clypBench: Telemetry[]
  }
}

const results: BenchResult[] = []
let workDir = ''
let filePath = ''

function appURL(path: string, host: string): string {
  const url = new URL(base)
  url.hostname = host
  return new URL(`${appBasePath}${path}`, url.origin).href
}

/** Records the app's telemetry and, for forced routes, restricts ICE before any page script runs. */
async function prepareContext(context: BrowserContext, route: Route): Promise<void> {
  await context.addInitScript((forced: string) => {
    window.__clypBench = []
    const send = WebSocket.prototype.send
    WebSocket.prototype.send = function (data) {
      if (typeof data === 'string' && data.includes('transfer_telemetry')) {
        try {
          const parsed = JSON.parse(data) as { telemetry?: Telemetry }
          if (parsed.telemetry) window.__clypBench.push(parsed.telemetry)
        } catch {
          /* not ours */
        }
      }
      return send.call(this, data)
    }
    if (forced === 'lan') return
    // relay: no ICE servers and relay-only, so WebRTC can never connect and the
    // app falls back to the HTTP relay. turn: relay-only through the TURN servers.
    const override: RTCConfiguration =
      forced === 'relay' ? { iceServers: [], iceTransportPolicy: 'relay' } : { iceTransportPolicy: 'relay' }
    const Native = window.RTCPeerConnection
    class Forced extends Native {
      constructor(config?: RTCConfiguration) {
        super({ ...config, ...override })
      }
      setConfiguration(config?: RTCConfiguration) {
        super.setConfiguration({ ...config, ...override })
      }
    }
    window.RTCPeerConnection = Forced
  }, route === 'upload' ? 'lan' : route)
}

async function readPairingCode(page: Page): Promise<string> {
  const button = page.getByRole('button', { name: /Copy pairing code/ })
  await expect(button).toBeVisible()
  const label = await button.getAttribute('aria-label')
  const text = label && /\d/.test(label) ? label : await button.innerText()
  return text.replace(/\D/g, '')
}

async function pair(browser: Browser, route: Route) {
  const senderContext = await browser.newContext({ acceptDownloads: true })
  const receiverContext = await browser.newContext({ acceptDownloads: true })
  await prepareContext(senderContext, route)
  await prepareContext(receiverContext, route)
  const sender = await senderContext.newPage()
  const receiver = await receiverContext.newPage()
  await sender.goto(appURL('/', 'localhost'))
  const roomURL = new URL(appURL('/receive', '127.0.0.1'))
  roomURL.hash = `code=${await readPairingCode(sender)}`
  await receiver.goto(roomURL.href)
  await expect(receiver.getByRole('heading', { name: 'Waiting for approval' })).toBeVisible()
  await sender.getByRole('button', { name: /^Accept & start for / }).click()
  await expect(sender.getByText('2 participants connected')).toBeVisible()
  await expect(receiver.getByText('2 participants connected')).toBeVisible()
  return { senderContext, receiverContext, sender, receiver }
}

/** Main-thread busy seconds so far (Chrome DevTools Performance metrics). */
async function cpuMeter(page: Page) {
  const cdp = await page.context().newCDPSession(page)
  await cdp.send('Performance.enable')
  return async () => {
    const { metrics } = await cdp.send('Performance.getMetrics')
    return metrics.find((m) => m.name === 'TaskDuration')?.value ?? 0
  }
}

async function telemetry(page: Page): Promise<Telemetry[]> {
  return page.evaluate(() => window.__clypBench)
}

const mbps = (bytes: number | undefined, ms: number | undefined) =>
  bytes && ms ? Math.round((bytes / 1e6 / (ms / 1000)) * 10) / 10 : undefined

test.beforeAll(async () => {
  if (!LOCAL_HOSTS.has(base.hostname) && process.env.BENCH_ALLOW_REMOTE !== '1') {
    throw new Error(`Refusing to benchmark ${base.origin}: it uploads ${sizeMB} MB per run. Set BENCH_ALLOW_REMOTE=1 for a server you own.`)
  }
  for (const route of routes) if (!ROUTES.has(route)) throw new Error(`Unknown route "${route}"`)
  if (!Number.isFinite(sizeMB) || sizeMB < 1 || sizeMB > 4096) throw new Error('BENCH_MB must be 1..4096')
  workDir = await mkdtemp(join(tmpdir(), 'clyp-bench-'))
  filePath = join(workDir, 'payload.bin')
  // Random bytes, so nothing on the path can compress them.
  const out = createWriteStream(filePath)
  for (let i = 0; i < sizeMB; i++) {
    if (!out.write(randomBytes(1024 * 1024))) await new Promise<void>((resolve) => out.once('drain', () => resolve()))
  }
  await new Promise<void>((resolve, reject) => out.end((error?: Error | null) => (error ? reject(error) : resolve())))
})

test.afterAll(async () => {
  if (workDir) await rm(workDir, { recursive: true, force: true })
  if (results.length === 0) return
  console.log('\nClyp transfer benchmark')
  console.table(
    results.map((r) => ({
      route: r.route,
      run: r.run,
      MB: r.sizeMB,
      used: r.actualMode,
      'send MB/s': r.sendMBps ?? '-',
      'stored MB/s': r.storedMBps ?? '-',
      'wall MB/s': r.wallMBps,
      'hash ms': r.hashMs ?? '-',
      'write ms': r.writeMs ?? '-',
      'verify ms': r.verifyMs ?? '-',
      ch: r.channels ?? '-',
      'cpu snd %': r.senderCpuPct,
      'cpu rcv %': r.receiverCpuPct,
      'upload MB/s': r.uploadMBps ?? '-',
      note: r.note ?? '',
    })),
  )
  if (process.env.BENCH_OUT) {
    await writeFile(process.env.BENCH_OUT, `${JSON.stringify({ at: new Date().toISOString(), baseURL: base.origin, results }, null, 2)}\n`)
    console.log(`Results written to ${process.env.BENCH_OUT}`)
  }
})

for (const route of routes) {
  for (let run = 1; run <= runs; run++) {
    test(`${route} #${run} (${sizeMB} MB)`, async ({ browser }) => {
      const bytes = sizeMB * 1024 * 1024
      const fileName = `bench-${route}-${run}-${Date.now()}.bin`
      // Generous: 1 MB/s plus set-up, and the relay fallback delay.
      const transferTimeout = 120_000 + sizeMB * 1000
      // A fresh name per run (a hard link: no copy), so the room never sees a resend.
      const runFile = join(workDir, fileName)
      await link(filePath, runFile)
      const rooms = await pair(browser, route)
      try {
        const senderCpu = await cpuMeter(rooms.sender)
        const receiverCpu = await cpuMeter(rooms.receiver)
        const cpu0 = [await senderCpu(), await receiverCpu()]
        const startedAt = Date.now()
        await rooms.sender.locator('input[type="file"]').last().setInputFiles(runFile)
        await expect
          .poll(async () => (await telemetry(rooms.receiver)).some((t) => t.event === 'received' || t.event === 'failed'), {
            timeout: transferTimeout,
            intervals: [500],
          })
          .toBe(true)
        const wallMs = Date.now() - startedAt
        const cpu1 = [await senderCpu(), await receiverCpu()]
        const sent = (await telemetry(rooms.sender)).filter((t) => t.event === 'completed').at(-1)
        const got = (await telemetry(rooms.receiver)).filter((t) => t.event === 'received' || t.event === 'failed').at(-1)!
        const result: BenchResult = {
          route,
          run,
          sizeMB,
          actualMode: sent?.mode ?? got.mode,
          sendMBps: mbps(sent?.bytes, sent?.duration_ms),
          hashMs: sent?.hash_ms,
          channels: sent?.channels,
          chunkBytes: sent?.chunk_bytes,
          storedMBps: mbps(got.bytes, got.duration_ms),
          writeMs: got.write_ms,
          verifyMs: got.verify_ms,
          wallMBps: mbps(bytes, wallMs) ?? 0,
          senderCpuPct: Math.round(((cpu1[0] - cpu0[0]) / (wallMs / 1000)) * 100),
          receiverCpuPct: Math.round(((cpu1[1] - cpu0[1]) / (wallMs / 1000)) * 100),
        }
        const expected = { lan: 'webrtc_lan', relay: 'http_relay', turn: 'webrtc_turn', upload: undefined }[route]
        if (got.event === 'failed') result.note = `failed: ${got.reason ?? 'unknown'}`
        else if (expected && result.actualMode !== expected) result.note = `expected ${expected}`

        if (route === 'upload') {
          let firstStart = 0
          let lastEnd = 0
          let parts = 0
          rooms.sender.on('request', (request) => {
            if (request.method() === 'PATCH' && request.url().includes('/v1/uploads/') && firstStart === 0) firstStart = Date.now()
          })
          rooms.sender.on('requestfinished', (request) => {
            if (request.method() === 'PATCH' && request.url().includes('/v1/uploads/')) {
              parts++
              lastEnd = Date.now()
            }
          })
          await rooms.sender.getByRole('button', { name: 'Create share link' }).first().click()
          const dialog = rooms.sender.getByRole('dialog', { name: 'Create a share link?' })
          await dialog.getByRole('button', { name: 'Create share link' }).click()
          await expect(rooms.sender.getByRole('list', { name: 'Files and uploads' }).getByText(fileName)).toBeVisible({
            timeout: transferTimeout,
          })
          await expect.poll(() => parts, { timeout: transferTimeout }).toBeGreaterThan(0)
          result.uploadMBps = mbps(bytes, lastEnd - firstStart)
          result.uploadParts = parts
        }
        results.push(result)
      } finally {
        await rooms.senderContext.close()
        await rooms.receiverContext.close()
        await rm(runFile, { force: true })
      }
    })
  }
}
