import { readFile } from 'node:fs/promises'
import { expect, test, type Browser, type BrowserContext, type Page } from '@playwright/test'

declare global {
  interface Window {
    __clypPeerConnections: RTCPeerConnection[]
  }
}

interface RoomPair {
  senderContext: BrowserContext
  receiverContext: BrowserContext
  sender: Page
  receiver: Page
  roomCode: string
}

interface ConnectionEvidence {
  connectionState: RTCPeerConnectionState
  iceConnectionState: RTCIceConnectionState
  localCandidateType?: RTCIceCandidateType
  remoteCandidateType?: RTCIceCandidateType
}

const baseURL = process.env.CLYP_BASE_URL ?? 'http://127.0.0.1:18082'
const base = new URL(baseURL)
const appBasePath = base.pathname.replace(/\/+$/, '')
const senderOrigin = process.env.CLYP_SENDER_URL ?? originWithHost('localhost')
const receiverOrigin = process.env.CLYP_RECEIVER_URL ?? originWithHost('127.0.0.1')

function appURL(path: string, origin: string): string {
  return new URL(`${appBasePath}${path.startsWith('/') ? path : `/${path}`}`, origin).href
}

function originWithHost(host: string): string {
  const url = new URL(base)
  url.hostname = host
  return url.origin
}

async function monitorWebRTC(context: BrowserContext): Promise<void> {
  await context.addInitScript(() => {
    const peers: RTCPeerConnection[] = []
    const NativePeerConnection = window.RTCPeerConnection
    const TrackedPeerConnection = new Proxy(NativePeerConnection, {
      construct(target, args, newTarget) {
        const peer = Reflect.construct(target, args, newTarget) as RTCPeerConnection
        window.__clypPeerConnections.push(peer)
        return peer
      },
    })

    Object.defineProperty(window, '__clypPeerConnections', {
      configurable: true,
      value: peers,
    })
    Object.defineProperty(window, 'RTCPeerConnection', {
      configurable: true,
      writable: true,
      value: TrackedPeerConnection,
    })
  })
}

async function getConnectionEvidence(page: Page): Promise<ConnectionEvidence[]> {
  return page.evaluate(async () => {
    const peers = window.__clypPeerConnections ?? []
    return Promise.all(peers.map(async (peer) => {
      const stats = await peer.getStats()
      const pair = Array.from(stats.values()).find(
        (report): report is RTCIceCandidatePairStats =>
          report.type === 'candidate-pair' &&
          report.state === 'succeeded' &&
          report.nominated,
      )
      const candidateType = (id: string): RTCIceCandidateType | undefined => {
        const candidate = stats.get(id)
        return candidate?.type === 'local-candidate' || candidate?.type === 'remote-candidate'
          ? candidate.candidateType
          : undefined
      }

      return {
        connectionState: peer.connectionState,
        iceConnectionState: peer.iceConnectionState,
        localCandidateType: pair ? candidateType(pair.localCandidateId) : undefined,
        remoteCandidateType: pair ? candidateType(pair.remoteCandidateId) : undefined,
      }
    }))
  })
}

async function readPairingCode(page: Page): Promise<string> {
  const button = page.getByRole('button', { name: /Copy pairing code/ })
  await expect(button).toBeVisible()
  const label = await button.getAttribute('aria-label')
  const text = label && /\d/.test(label) ? label : await button.innerText()
  const code = text.replace(/\D/g, '')
  expect(code).toMatch(/^\d{6}$/)
  return code
}

async function createRoomPair(browser: Browser, pin?: string): Promise<RoomPair> {
  const senderContext = await browser.newContext({ acceptDownloads: true })
  const receiverContext = await browser.newContext({ acceptDownloads: true })
  await monitorWebRTC(senderContext)
  await monitorWebRTC(receiverContext)

  const sender = await senderContext.newPage()
  const receiver = await receiverContext.newPage()
  await sender.goto(appURL('/', senderOrigin))

  if (pin) {
    await sender.getByRole('button', { name: 'Options' }).click()
    const options = sender.getByRole('dialog', { name: 'Options' })
    await options.getByRole('switch', { name: 'PIN' }).click()
    await options.locator('#compose-pin').fill(pin)
    await options.getByRole('button', { name: 'Close' }).click()
    await expect(options).toBeHidden()
  }

  const roomCode = await readPairingCode(sender)
  const roomURL = new URL(appURL('/receive', receiverOrigin))
  roomURL.hash = `code=${roomCode}`
  await receiver.goto(roomURL.href)

  if (pin) {
    const pinField = receiver.getByRole('textbox', { name: 'Room PIN' })
    await expect(pinField).toBeVisible()
    await pinField.fill('000000')
    await receiver.getByRole('button', { name: 'Continue' }).click()
    await expect(receiver.getByText('That PIN is incorrect. Try again.')).toBeVisible()
    await pinField.fill(pin)
    await receiver.getByRole('button', { name: 'Continue' }).click()
  }

  await expect(receiver.getByRole('heading', { name: 'Waiting for approval' })).toBeVisible()
  await sender.getByRole('button', { name: 'Accept & start' }).click()
  await expect(sender.getByText('2 participants connected')).toBeVisible()
  await expect(receiver.getByText('2 participants connected')).toBeVisible()
  await expect.poll(async () => getConnectionEvidence(sender), { timeout: 30_000 }).toEqual(
    expect.arrayContaining([
      expect.objectContaining({
        connectionState: 'connected',
        iceConnectionState: 'connected',
        localCandidateType: 'host',
        remoteCandidateType: 'host',
      }),
    ]),
  )

  return { senderContext, receiverContext, sender, receiver, roomCode }
}

async function sendTestFile(sender: Page, name: string, content: string): Promise<void> {
  await sender.locator('input[type="file"]').last().setInputFiles({
    name,
    mimeType: 'text/plain',
    buffer: Buffer.from(content),
  })
  await expect(sender.getByText('sent', { exact: true })).toBeVisible({ timeout: 45_000 })
}

async function approveRejoin(owner: Page, rejoining: Page): Promise<void> {
  const approve = owner.getByRole('button', { name: /Approve participant/ })
  await expect.poll(async () => {
    return (
      (await approve.count()) > 0 ||
      (await owner.getByText('2 participants connected').count()) > 0
    )
  }, { timeout: 30_000 }).toBe(true)

  if (await approve.count()) await approve.first().click()
  await expect(rejoining.getByText('2 participants connected')).toBeVisible({ timeout: 30_000 })
}

test('discovers a PIN-protected room from its QR URL, transfers directly, and restores the session', async ({ browser }) => {
  const pin = '482615'
  const fileName = 'direct-webrtc-e2e.txt'
  const content = `direct WebRTC payload ${Date.now()}`
  const pair = await createRoomPair(browser, pin)

  try {
    await sendTestFile(pair.sender, fileName, content)
    await expect(pair.receiver.getByRole('button', { name: `Download ${fileName}` })).toBeVisible()

    await expect.poll(async () => {
      const evidence = await getConnectionEvidence(pair.sender)
      return evidence.some(
        (connection) =>
          connection.connectionState === 'connected' &&
          connection.iceConnectionState === 'connected' &&
          connection.localCandidateType === 'host' &&
          connection.remoteCandidateType === 'host',
      )
    }, { timeout: 30_000 }).toBe(true)

    const [download] = await Promise.all([
      pair.receiver.waitForEvent('download'),
      pair.receiver.getByRole('button', { name: `Download ${fileName}` }).click(),
    ])
    const directDownloadPath = await download.path()
    expect(directDownloadPath).not.toBeNull()
    expect(await readFile(directDownloadPath!)).toEqual(Buffer.from(content))

    await pair.sender.reload()
    await expect(pair.sender.getByRole('heading', { name: 'Live room' })).toBeVisible()
    await expect(pair.sender.getByText(pair.roomCode, { exact: true })).toBeVisible()
    await approveRejoin(pair.receiver, pair.sender)
    await expect(pair.receiver.getByText(`${fileName} · ${Buffer.byteLength(content)} B`)).toBeVisible()
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
  }
})

test('converts a direct transfer into a protected share and downloads it after approval', async ({ browser }) => {
  const fileName = 'link-conversion-e2e.txt'
  const content = `converted share payload ${Date.now()}`
  const linkPIN = '731492'
  const pair = await createRoomPair(browser)
  const linkReceiverContext = await browser.newContext({ acceptDownloads: true })
  await linkReceiverContext.addInitScript(() => {
    Object.defineProperty(window, 'showSaveFilePicker', { configurable: true, value: undefined })
  })

  try {
    await sendTestFile(pair.sender, fileName, content)
    await pair.sender.getByRole('button', { name: 'Create share link' }).click()

    const conversion = pair.sender.getByRole('dialog', { name: 'Create a share link?' })
    await conversion.getByRole('checkbox', { name: 'Protect link with a PIN' }).check()
    await conversion.getByRole('textbox', { name: 'Share PIN' }).fill(linkPIN)
    await conversion.getByRole('button', { name: 'Create share link' }).click()

    await expect(pair.sender.getByRole('heading', { name: 'Your files' })).toBeVisible()
    const accessDetails = pair.sender.getByRole('button', { name: 'Share details; hold to copy access code' })
    await expect(accessDetails.locator('code')).toHaveText(/^\d{8}$/)
    const shareCode = (await accessDetails.locator('code').innerText()).trim()
    const shareId = await pair.sender.evaluate(() => {
      const raw = window.sessionStorage.getItem('clyp.active-share-session.v1')
      if (!raw) return null
      try {
        const record = JSON.parse(raw) as { shareId?: unknown }
        return typeof record.shareId === 'string' ? record.shareId : null
      } catch {
        return null
      }
    })
    expect(shareId).toMatch(/^shr_[a-z2-7]{26}$/)
    await expect(pair.sender.getByText(fileName)).toBeVisible({ timeout: 45_000 })

    const recoveryDownload = await Promise.all([
      pair.sender.waitForEvent('download'),
      pair.sender.getByRole('button', { name: 'Save recovery file' }).click(),
    ]).then(([download]) => download)
    const recoveryPath = await recoveryDownload.path()
    expect(recoveryPath).not.toBeNull()

    const recipient = await linkReceiverContext.newPage()
    const shareURL = new URL(appURL('/receive', receiverOrigin))
    shareURL.hash = `code=${shareCode}`
    await recipient.goto(shareURL.href)
    await expect(recipient.getByRole('heading', { name: 'Open share' })).toBeVisible()
    await recipient.getByRole('textbox', { name: 'PIN' }).fill(linkPIN)
    await recipient.getByRole('button', { name: 'Request access' }).click()
    await expect(recipient.getByRole('status', { name: 'Waiting for approval' })).toBeVisible()

    const manageURL = new URL(appURL(`/manage/${shareId}`, senderOrigin))
    await pair.sender.goto(manageURL.href)
    await expect(pair.sender.getByRole('button', { name: 'Choose recovery file' })).toBeVisible()
    await pair.sender.locator('#manage-recovery-file').setInputFiles({
      name: recoveryDownload.suggestedFilename(),
      mimeType: 'application/json',
      buffer: await readFile(recoveryPath!),
    })
    await expect(pair.sender.getByText('Waiting for your decision')).toBeVisible()
    await pair.sender.getByRole('button', { name: /Approve request received/ }).click()

    await expect(recipient.getByRole('button', { name: 'Open share' })).toBeEnabled({ timeout: 45_000 })
    const recipientPIN = recipient.getByRole('textbox', { name: 'PIN' })
    await recipientPIN.fill('000000')
    await expect(recipientPIN).toHaveValue('000000')
    await recipient.getByRole('button', { name: 'Open share' }).click()
    await expect(recipient.getByRole('alert')).toBeVisible()
    await expect(recipientPIN).toHaveValue('')
    await recipientPIN.fill(linkPIN)
    await expect(recipientPIN).toHaveValue(linkPIN)
    await recipient.getByRole('button', { name: 'Open share' }).click()

    const downloadButton = recipient.getByRole('button', { name: `Download ${fileName}` })
    await expect(downloadButton).toBeVisible()
    await downloadButton.click()
    await expect(recipient.getByRole('button', { name: `Save ${fileName}` })).toBeVisible()
    const [download] = await Promise.all([
      recipient.waitForEvent('download'),
      recipient.getByRole('button', { name: `Save ${fileName}` }).click(),
    ])
    const downloadPath = await download.path()
    expect(downloadPath).not.toBeNull()
    expect(await readFile(downloadPath!)).toEqual(Buffer.from(content))
  } finally {
    await Promise.all([
      pair.senderContext.close(),
      pair.receiverContext.close(),
      linkReceiverContext.close(),
    ])
  }
})
