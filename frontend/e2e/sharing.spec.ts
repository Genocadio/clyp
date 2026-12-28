import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, test, type Browser, type BrowserContext, type Page } from '@playwright/test'

declare global {
  interface Window {
    __clypPeerConnections: RTCPeerConnection[]
    __clypRoomSockets: WebSocket[]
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
    const sockets: WebSocket[] = []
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
    const NativeWebSocket = window.WebSocket
    const TrackedWebSocket = new Proxy(NativeWebSocket, {
      construct(target, args, newTarget) {
        const socket = Reflect.construct(target, args, newTarget) as WebSocket
        window.__clypRoomSockets.push(socket)
        return socket
      },
    })
    Object.defineProperty(window, '__clypRoomSockets', {
      configurable: true,
      value: sockets,
    })
    Object.defineProperty(window, 'WebSocket', {
      configurable: true,
      writable: true,
      value: TrackedWebSocket,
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
  expect(code).toMatch(/^\d{7}$/)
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
  await sender.getByRole('button', { name: /^Accept & start for / }).click()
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

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

function activityRow(page: Page, fileName: string) {
  return page
    .getByRole('list', { name: 'Room activity' })
    .getByRole('listitem')
    .filter({ has: page.getByRole('button', { name: `Expand filename ${fileName}` }) })
}

async function sendTestFile(sender: Page, name: string, content: string): Promise<void> {
  await sender.locator('input[type="file"]').last().setInputFiles({
    name,
    mimeType: 'text/plain',
    buffer: Buffer.from(content),
  })
  await expect(activityRow(sender, name)).toContainText(/Sent to /, { timeout: 45_000 })
}

async function approveRejoinIfRequested(owner: Page, rejoining: Page): Promise<void> {
  const approve = owner.getByRole('button', { name: /^Approve / })
  const requested = await approve
    .first()
    .waitFor({ state: 'visible', timeout: 15_000 })
    .then(() => true)
    .catch(() => false)
  if (!requested) return
  await approve.first().click()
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
    await expect(pair.sender.getByRole('button', { name: 'Add member' })).toBeVisible()
    await expect(pair.sender.getByText('2 participants connected')).toBeVisible()
    await pair.sender.getByRole('button', { name: 'Add member' }).click()
    await expect(pair.sender.getByText(pair.roomCode, { exact: true })).toBeVisible()
    const qrDialog = pair.sender.getByRole('dialog', { name: 'Scan to join this room' })
    await pair.sender.getByRole('button', { name: 'Add member' }).hover()
    await pair.sender.mouse.down()
    await pair.sender.waitForTimeout(700)
    await pair.sender.mouse.up()
    await expect(qrDialog).toBeVisible()
    await qrDialog.getByRole('button', { name: 'Close' }).click()
    await approveRejoinIfRequested(pair.receiver, pair.sender)
    const senderSecurityEmoji = pair.sender.locator('ol[aria-label^="Security emoji:"]')
    const receiverSecurityEmoji = pair.receiver.locator('ol[aria-label^="Security emoji:"]')
    await expect(senderSecurityEmoji).toBeVisible({ timeout: 30_000 })
    await expect(receiverSecurityEmoji).toBeVisible({ timeout: 30_000 })
    const senderEmojiLabel = await senderSecurityEmoji.getAttribute('aria-label')
    expect(senderEmojiLabel).not.toBeNull()
    await expect(receiverSecurityEmoji).toHaveAttribute('aria-label', senderEmojiLabel!)
    await pair.receiver.getByRole('button', { name: 'Emoji match' }).click()
    await expect.poll(async () => getConnectionEvidence(pair.sender), { timeout: 30_000 }).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          connectionState: 'connected',
          iceConnectionState: 'connected',
          localCandidateType: 'host',
          remoteCandidateType: 'host',
        }),
      ]),
    )
    await expect(pair.sender.getByRole('button', { name: 'Attach files' })).toBeEnabled()
    await expect(pair.sender.getByRole('button', { name: 'Write a note' })).toBeEnabled()
    await expect(pair.receiver.getByText(fileName, { exact: true })).toBeVisible()

    const restoredFile = 'after-signaling-reconnect.txt'
    await sendTestFile(pair.sender, restoredFile, 'sent after signaling reconnection')
    await expect(pair.receiver.getByRole('button', { name: `Download ${restoredFile}` })).toBeVisible()

    await pair.sender.evaluate(() => {
      const socket = [...window.__clypRoomSockets].reverse().find((candidate) =>
        candidate.readyState === WebSocket.OPEN && new URL(candidate.url).pathname.endsWith('/signal'),
      )
      if (!socket) throw new Error('No open signaling socket to interrupt.')
      socket.close()
    })
    await expect(pair.sender.getByRole('button', { name: 'Attach files' })).toBeDisabled()
    await expect(pair.sender.getByRole('button', { name: 'Write a note' })).toBeDisabled()
    await approveRejoinIfRequested(pair.receiver, pair.sender)
    const signalingRecoveryFile = 'after-socket-reconnect.txt'
    await sendTestFile(pair.sender, signalingRecoveryFile, 'sent after same-session signaling recovery')
    await expect(pair.receiver.getByRole('button', { name: `Download ${signalingRecoveryFile}` })).toBeVisible()

    await pair.sender.getByRole('button', { name: 'Write a note' }).click()
    await pair.sender.getByRole('textbox', { name: 'Note for connected peers' }).fill('note waits for the connection')
    await pair.sender.evaluate(() => {
      const peer = window.__clypPeerConnections.find((connection) => connection.connectionState === 'connected')
      if (!peer) throw new Error('No connected peer to interrupt.')
      peer.close()
    })
    await expect(pair.sender.getByRole('button', { name: 'Send note' })).toBeDisabled()
    await expect(pair.sender.getByRole('button', { name: 'Send note' })).toBeEnabled({ timeout: 30_000 })
    await pair.sender.getByRole('button', { name: 'Send note' }).click()
    await expect(pair.receiver.getByRole('button', { name: /Expand note Note-\d+\.txt/ }).first()).toContainText('note waits for the connection')

    const reconnectedFile = 'after-reconnect.txt'
    await sendTestFile(pair.sender, reconnectedFile, 'sent after WebRTC reconnection')
    await expect(pair.receiver.getByRole('button', { name: `Download ${reconnectedFile}` })).toBeVisible()
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
  }
})

test('room composer keeps file selection compact and supports drag and drop', async ({ browser }) => {
  const pair = await createRoomPair(browser)
  try {
    await pair.senderContext.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: senderOrigin })
    await expect(pair.sender.getByRole('button', { name: 'Choose files to send' })).toBeVisible()
    await expect(pair.sender.getByRole('button', { name: 'Write a note' })).toBeVisible()
    await expect(pair.sender.getByRole('button', { name: 'Attach files' })).toBeHidden()
    const addMember = pair.sender.getByRole('button', { name: 'Add member' })
    await addMember.click()
    await expect(pair.sender.getByText(pair.roomCode, { exact: true })).toBeVisible()
    await expect.poll(() => pair.sender.evaluate(() => navigator.clipboard.readText())).toBe(pair.roomCode)

    await addMember.hover()
    await pair.sender.mouse.down()
    await pair.sender.waitForTimeout(700)
    await pair.sender.mouse.up()
    const qrDialog = pair.sender.getByRole('dialog', { name: 'Scan to join this room' })
    await expect(qrDialog).toBeVisible()
    await qrDialog.getByRole('button', { name: 'Close' }).click()

    const chosenFile = 'chat-attachment.txt'
    const fileChooser = pair.sender.waitForEvent('filechooser')
    await pair.sender.getByRole('button', { name: 'Choose files to send' }).click()
    await (await fileChooser).setFiles({
      name: chosenFile,
      mimeType: 'text/plain',
      buffer: Buffer.from('sent from the central button'),
    })
    await expect(pair.receiver.getByRole('button', { name: `Download ${chosenFile}` })).toBeVisible()
    await expect(pair.sender.getByRole('button', { name: 'Attach files' })).toBeVisible()
    await expect(pair.sender.getByRole('list', { name: 'Room activity' })).toContainText(chosenFile)
    await expect(pair.receiver.getByRole('list', { name: 'Room activity' })).toContainText(chosenFile)

    const droppedFile = 'dropped-room-file.txt'
    const dataTransfer = await pair.sender.evaluateHandle(({ name, content }) => {
      const transfer = new DataTransfer()
      transfer.items.add(new File([content], name, { type: 'text/plain' }))
      return transfer
    }, { name: droppedFile, content: 'sent by dropping onto the room' })
    await pair.sender.evaluate((transfer) => {
      window.dispatchEvent(new DragEvent('dragenter', { bubbles: true, dataTransfer: transfer }))
    }, dataTransfer)
    await expect(pair.sender.getByText('Drop files to send directly')).toBeVisible()
    await pair.sender.evaluate((transfer) => {
      window.dispatchEvent(new DragEvent('drop', { bubbles: true, dataTransfer: transfer }))
    }, dataTransfer)
    await expect(pair.receiver.getByRole('button', { name: `Download ${droppedFile}` })).toBeVisible()

    await pair.sender.reload()
    await expect(pair.sender.getByRole('button', { name: 'Add member' })).toBeVisible()
    await pair.sender.getByRole('button', { name: 'Add member' }).click()
    await expect(pair.sender.getByText(pair.roomCode, { exact: true })).toBeVisible()
    await approveRejoinIfRequested(pair.receiver, pair.sender)
    await expect(pair.receiver.getByRole('button', { name: `Download ${droppedFile}` })).toBeVisible()
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
  }
})

test('shows outbound and inbound progress in the room chat', async ({ browser }) => {
  const pair = await createRoomPair(browser)
  const fileName = 'large-progress-e2e-file-with-long-name-for-expansion.bin'

  try {
    const fileChooser = pair.sender.waitForEvent('filechooser')
    await pair.sender.getByRole('button', { name: 'Choose files to send' }).click()
    await (await fileChooser).setFiles({
      name: fileName,
      mimeType: 'application/octet-stream',
      buffer: Buffer.alloc(12 * 1024 * 1024, 97),
    })

    const fileNamePattern = escapeRegExp(fileName)
    await expect(pair.sender.getByRole('progressbar', { name: new RegExp(`Sending ${fileNamePattern} to `) })).toBeVisible()
    await expect(pair.receiver.getByRole('progressbar', { name: new RegExp(`Receiving ${fileNamePattern} from `) })).toBeVisible()
    const senderFileName = pair.sender.getByRole('button', { name: `Expand filename ${fileName}` })
    const receiverFileName = pair.receiver.getByRole('button', { name: `Expand filename ${fileName}` })
    const senderActivityItem = pair.sender.getByRole('list', { name: 'Room activity' }).getByRole('listitem').filter({ has: senderFileName })
    const receiverActivityItem = pair.receiver.getByRole('list', { name: 'Room activity' }).getByRole('listitem').filter({ has: receiverFileName })
    await expect(senderActivityItem).toContainText('Started')
    await expect(receiverActivityItem).toContainText(/Started|Received/)
    await expect(senderFileName).not.toContainText(fileName)
    await senderFileName.click()
    await expect(pair.sender.getByRole('button', { name: `Shorten filename ${fileName}` })).toContainText(fileName)
    await expect(receiverFileName).toBeVisible()
    await expect(pair.receiver.getByRole('button', { name: `Download ${fileName}` })).toBeVisible({ timeout: 30_000 })
    await pair.receiver.getByRole('button', { name: `Expand filename ${fileName}` }).click()
    await expect(pair.receiver.getByRole('button', { name: `Shorten filename ${fileName}` })).toContainText(fileName)
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
  }
})

test('room host can disconnect a peer from the expanded avatar stack', async ({ browser }) => {
  const pair = await createRoomPair(browser)
  const thirdContext = await browser.newContext()
  await monitorWebRTC(thirdContext)
  const thirdPeer = await thirdContext.newPage()

  try {
    const joinURL = new URL(appURL('/receive', receiverOrigin))
    joinURL.hash = `code=${pair.roomCode}`
    await thirdPeer.goto(joinURL.href)
    await expect(thirdPeer.getByRole('heading', { name: 'Waiting for approval' })).toBeVisible()

    const approveButton = pair.sender.getByRole('button', { name: /^Approve / })
    await expect(approveButton).toBeVisible({ timeout: 30_000 })
    await approveButton.click()
    await expect(pair.sender.getByText('3 participants connected')).toBeVisible()
    await expect(thirdPeer.getByText('3 participants connected')).toBeVisible()

    await pair.sender.getByRole('button', { name: 'Expand avatars for 3 participants' }).click()
    const disconnectButton = pair.sender.getByRole('button', { name: /^Disconnect / }).first()
    await expect(disconnectButton).toBeVisible()
    await disconnectButton.click()

    await expect(pair.receiver.getByRole('heading', { name: 'Enter code' })).toBeVisible()
    await expect(pair.sender.getByText('2 participants connected')).toBeVisible()
    await expect(thirdPeer.getByText('2 participants connected')).toBeVisible()
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close(), thirdContext.close()])
  }
})

test('returns to compose with a fresh room QR when the active room is unavailable', async ({ browser }) => {
  const pair = await createRoomPair(browser)
  try {
    await pair.sender.route('**/v1/rooms/*/ticket', (route) => route.fulfill({
      status: 404,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'room_unavailable', message: 'room is unavailable' } }),
    }))
    await pair.sender.evaluate(() => {
      const socket = [...window.__clypRoomSockets].reverse().find((candidate) =>
        candidate.readyState === WebSocket.OPEN && new URL(candidate.url).pathname.endsWith('/signal'),
      )
      if (!socket) throw new Error('No open signaling socket to interrupt.')
      socket.close()
    })

    await expect(pair.sender.getByRole('button', { name: 'Send directly' })).toBeVisible({ timeout: 15_000 })
    await expect(pair.sender.getByRole('button', { name: 'Add member' })).toBeHidden()
    await expect.poll(() => readPairingCode(pair.sender)).not.toBe(pair.roomCode)
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
  }
})

test('sends live-room notes as selectable and copyable text', async ({ browser }) => {
  const pair = await createRoomPair(browser)
  const noteText = 'const roomCode = "123456"\nawait connect(roomCode)'

  try {
    await pair.sender.setViewportSize({ width: 390, height: 844 })
    await pair.receiver.setViewportSize({ width: 390, height: 844 })
    const senderScrollHeight = await pair.sender.evaluate(() => Math.max(document.documentElement.scrollHeight, document.body.scrollHeight))
    expect(senderScrollHeight).toBeLessThanOrEqual(844)
    await expect(pair.sender.getByRole('button', { name: 'Choose files to send' })).toBeVisible()
    await pair.sender.getByRole('button', { name: 'Write a note' }).click()
    await expect(pair.sender.getByRole('button', { name: 'Attach files' })).toBeHidden()
    await expect(pair.sender.getByRole('button', { name: 'Choose files to send' })).toBeHidden()
    await expect(pair.sender.getByRole('button', { name: 'Close note' })).toBeVisible()
    await expect(pair.sender.getByRole('button', { name: 'Minimize note editor' })).toBeVisible()
    await expect(pair.sender.getByRole('button', { name: 'Add member' })).toBeHidden()
    await pair.sender.getByRole('button', { name: 'Minimize note editor' }).click()
    await expect(pair.sender.getByRole('button', { name: 'Add member' })).toBeVisible()
    await pair.sender.getByRole('button', { name: 'Maximize note editor' }).click()
    await expect(pair.sender.getByRole('button', { name: 'Add member' })).toBeHidden()
    const editorScrollHeight = await pair.sender.evaluate(() => Math.max(document.documentElement.scrollHeight, document.body.scrollHeight))
    expect(editorScrollHeight).toBeLessThanOrEqual(844)
    await pair.sender.getByRole('textbox', { name: 'Note for connected peers' }).fill(noteText)
    await pair.sender.getByRole('button', { name: 'Send note' }).click()
    await expect(pair.sender.getByRole('button', { name: 'Attach files' })).toBeVisible()

    const noteToggle = pair.receiver.getByRole('button', { name: /Expand note Note-\d+\.txt/ }).first()
    await expect(noteToggle).toBeVisible({ timeout: 30_000 })
    await expect(noteToggle).toContainText('const roomCode = "123456"')
    await expect(noteToggle).toContainText('await connect(roomCode)')
    await expect(noteToggle).not.toContainText('.txt')
    await noteToggle.click()
    const notePreview = pair.receiver.getByLabel(/Selectable text from Note-\d+\.txt/)
    await expect(notePreview).toContainText('const roomCode = "123456"', { timeout: 30_000 })
    await expect(notePreview).toContainText('await connect(roomCode)')
    const copyButton = pair.receiver.getByRole('button', { name: /Copy Note-\d+\.txt/ })
    await pair.receiverContext.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: receiverOrigin })
    await copyButton.click()
    await expect(pair.receiver.getByRole('button', { name: /Copied Note-\d+\.txt/ })).toBeVisible()
    await expect.poll(() => pair.receiver.evaluate(() => navigator.clipboard.readText())).toBe(noteText)
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
  }
})

test('converts a direct transfer into a PIN-protected share and downloads it', async ({ browser }) => {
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
    await expect(accessDetails.locator('code')).toHaveText(/^\d{3} ?\d{4}$/)
    const shareCode = (await accessDetails.locator('code').innerText()).replace(/\s/g, '')
    const shareId = await pair.sender.evaluate(() => {
      const raw = window.localStorage.getItem('clyp.active-share-session.v1')
      if (!raw) return null
      try {
        const record = JSON.parse(raw) as { data?: { shareId?: unknown } }
        return typeof record.data?.shareId === 'string' ? record.data.shareId : null
      } catch {
        return null
      }
    })
    expect(shareId).toMatch(/^shr_[a-z2-7]{26}$/)
    await expect(pair.sender.getByText(fileName)).toBeVisible({ timeout: 45_000 })

    const recipient = await linkReceiverContext.newPage()
    const shareURL = new URL(appURL('/receive', receiverOrigin))
    shareURL.hash = `code=${shareCode}`
    await recipient.goto(shareURL.href)
    await expect(recipient.getByRole('heading', { name: 'Open share' })).toBeVisible()
    const recipientPIN = recipient.getByRole('textbox', { name: 'PIN' })
    await recipientPIN.fill(linkPIN)
    await expect(recipientPIN).toHaveValue(linkPIN)
    await expect(recipient.getByRole('button', { name: 'Open share' })).toBeEnabled()
    await recipient.getByRole('button', { name: 'Open share' }).click()

    const downloadButton = recipient.getByRole('button', { name: `Download ${fileName}` })
    await expect(downloadButton).toBeVisible({ timeout: 45_000 })
    await downloadButton.click()
    await expect(recipient.getByRole('button', { name: `Save ${fileName}` })).toBeVisible({ timeout: 60_000 })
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

test('keeps one row and finishes the file after a mid-transfer signaling drop', async ({ browser }) => {
  const pair = await createRoomPair(browser)
  const fileName = 'reconnect-stability.bin'
  const size = 96 * 1024 * 1024
  const senderRow = activityRow(pair.sender, fileName)
  const receiverRow = activityRow(pair.receiver, fileName)
  const tempDir = await mkdtemp(join(tmpdir(), 'clyp-e2e-'))
  const filePath = join(tempDir, fileName)
  await writeFile(filePath, Buffer.alloc(size, 7))

  try {
    await pair.sender.locator('input[type="file"]').last().setInputFiles(filePath)
    await expect(
      pair.receiver.getByRole('progressbar', { name: new RegExp(`Receiving ${escapeRegExp(fileName)} from `) }),
    ).toBeVisible({ timeout: 60_000 })

    await pair.sender.evaluate(() => {
      const socket = [...window.__clypRoomSockets].reverse().find((candidate) =>
        candidate.readyState === WebSocket.OPEN && new URL(candidate.url).pathname.endsWith('/signal'),
      )
      if (!socket) throw new Error('No open signaling socket to interrupt.')
      socket.close()
    })

    await approveRejoinIfRequested(pair.receiver, pair.sender)

    await expect(pair.receiver.getByRole('button', { name: `Download ${fileName}` })).toBeVisible({ timeout: 120_000 })
    await expect(senderRow).toContainText(/Sent to /, { timeout: 120_000 })
    await expect(receiverRow).toHaveCount(1)
  } finally {
    await Promise.all([pair.senderContext.close(), pair.receiverContext.close()])
    await rm(tempDir, { recursive: true, force: true })
  }
})
