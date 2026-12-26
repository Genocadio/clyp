import assert from 'node:assert/strict'
import type { RoomJoinRequest } from '@/lib/api/types'
import { JoinWatchAborted, followPendingRequests, watchJoinRequest } from './room-join-events'

class FakeSocket {
  static all: FakeSocket[] = []
  onopen: ((event: unknown) => void) | null = null
  onmessage: ((event: { data: unknown }) => void) | null = null
  onclose: ((event: unknown) => void) | null = null
  onerror: ((event: unknown) => void) | null = null
  sent: string[] = []
  closed = false
  constructor(public url: string) {
    FakeSocket.all.push(this)
  }
  send(data: string) {
    this.sent.push(data)
  }
  close() {
    this.closed = true
  }
  open() {
    this.onopen?.({})
  }
  push(event: object) {
    this.onmessage?.({ data: JSON.stringify(event) })
  }
  drop() {
    this.onclose?.({})
  }
}

const request = (status: RoomJoinRequest['status']): RoomJoinRequest => ({
  id: 'jrn_1',
  room_id: 'rom_1',
  status,
  created_at: '2026-01-01T00:00:00Z',
  expires_at: '2026-01-01T00:02:00Z',
})

const tick = () => new Promise((resolve) => setTimeout(resolve, 5))
const base = {
  url: 'ws://x/events',
  statusToken: 'tok',
  createSocket: (url: string) => new FakeSocket(url),
  retryDelays: [1, 1, 1],
}

async function main() {
  // Pending, then approved: resolves on the push, authenticates with the token.
  FakeSocket.all = []
  const approved = watchJoinRequest(base)
  const first = FakeSocket.all[0]
  first.open()
  assert.deepEqual(JSON.parse(first.sent[0]), { type: 'authenticate', status_token: 'tok' })
  first.push({ type: 'join_status', request: request('pending') })
  first.push({ type: 'join_status', request: request('approved') })
  assert.equal((await approved).kind, 'approved')
  assert.ok(first.closed, 'socket closed after the decision')

  // A dropped socket reconnects; the server's first message catches up.
  FakeSocket.all = []
  const problems: boolean[] = []
  const reconnecting = watchJoinRequest({ ...base, onConnectionProblem: (p) => problems.push(p) })
  FakeSocket.all[0].open()
  FakeSocket.all[0].push({ type: 'join_status', request: request('pending') })
  FakeSocket.all[0].drop()
  await tick()
  assert.equal(FakeSocket.all.length, 2, 'reconnected')
  FakeSocket.all[1].open()
  FakeSocket.all[1].push({ type: 'join_status', request: request('rejected') })
  assert.equal((await reconnecting).kind, 'rejected')
  assert.ok(problems.includes(true) && problems.at(-1) === false)

  // Final errors resolve as unavailable.
  FakeSocket.all = []
  const gone = watchJoinRequest(base)
  FakeSocket.all[0].open()
  FakeSocket.all[0].push({ type: 'join_status', error: 'room_unavailable' })
  assert.deepEqual(await gone, { kind: 'unavailable', reason: 'room_unavailable' })

  // Sockets that never work: the HTTP check still finds the decision.
  FakeSocket.all = []
  let checks = 0
  const blocked = watchJoinRequest({
    ...base,
    checkOnce: async () => {
      checks++
      return request(checks >= 2 ? 'approved' : 'pending')
    },
  })
  for (let i = 0; i < 6 && FakeSocket.all.length > 0; i++) {
    FakeSocket.all.at(-1)!.drop()
    await tick()
  }
  assert.equal((await blocked).kind, 'approved')
  assert.ok(checks >= 2)

  // HTTP check that says the room is gone.
  FakeSocket.all = []
  const httpGone = watchJoinRequest({ ...base, checkOnce: async () => { throw new Error('room_unavailable') } })
  for (let i = 0; i < 4; i++) {
    FakeSocket.all.at(-1)?.drop()
    await tick()
  }
  assert.equal((await httpGone).kind, 'unavailable')

  // Abort stops waiting and closes the socket.
  FakeSocket.all = []
  const controller = new AbortController()
  const aborted = watchJoinRequest({ ...base, signal: controller.signal })
  controller.abort()
  await assert.rejects(aborted, JoinWatchAborted)
  assert.ok(FakeSocket.all[0].closed)

  // Garbage and unrelated messages are ignored.
  FakeSocket.all = []
  const noisy = watchJoinRequest(base)
  FakeSocket.all[0].onmessage?.({ data: 'not json' })
  FakeSocket.all[0].push({ type: 'other' })
  FakeSocket.all[0].push({ type: 'join_status', request: request('expired') })
  assert.equal((await noisy).kind, 'expired')

  // Host's pending list: pushes, reconnect, gone, forbidden, HTTP fallback.
  FakeSocket.all = []
  const lists: string[][] = []
  let goneCount = 0
  const hostAbort = new AbortController()
  followPendingRequests({
    ...base,
    participantToken: 'host',
    signal: hostAbort.signal,
    onRequests: (requests) => lists.push(requests.map((r) => r.id)),
    onGone: () => goneCount++,
    onForbidden: () => assert.fail('not forbidden'),
  })
  FakeSocket.all[0].open()
  assert.deepEqual(JSON.parse(FakeSocket.all[0].sent[0]), { type: 'authenticate', participant_token: 'host' })
  FakeSocket.all[0].push({ type: 'join_requests', requests: [] })
  FakeSocket.all[0].push({ type: 'join_requests', requests: [request('pending')] })
  FakeSocket.all[0].push({ type: 'join_requests' }) // omitted list means empty
  FakeSocket.all[0].drop()
  await tick()
  FakeSocket.all[1].open()
  FakeSocket.all[1].push({ type: 'join_requests', requests: [request('pending')] })
  FakeSocket.all[1].push({ type: 'join_requests', error: 'room_unavailable' })
  FakeSocket.all[1].drop() // the server closes after the error: no reconnect
  await tick()
  assert.deepEqual(lists, [[], ['jrn_1'], [], ['jrn_1']])
  assert.equal(goneCount, 1)
  assert.equal(FakeSocket.all.length, 2, 'stopped after the room was gone')

  FakeSocket.all = []
  let forbidden = 0
  followPendingRequests({
    ...base,
    participantToken: 'nope',
    signal: new AbortController().signal,
    onRequests: () => assert.fail('no list for a forbidden token'),
    onGone: () => assert.fail('not gone'),
    onForbidden: () => forbidden++,
  })
  FakeSocket.all[0].open()
  FakeSocket.all[0].push({ type: 'join_requests', requests: [], error: 'forbidden' })
  assert.equal(forbidden, 1)

  // Blocked sockets: the HTTP read keeps the list fresh, then reports the room gone.
  FakeSocket.all = []
  let reads = 0
  let goneOverHttp = 0
  const httpLists: number[] = []
  const blockedHost = new AbortController()
  followPendingRequests({
    ...base,
    participantToken: 'host',
    signal: blockedHost.signal,
    onRequests: (requests) => httpLists.push(requests.length),
    onGone: () => goneOverHttp++,
    onForbidden: () => assert.fail('not forbidden'),
    checkOnce: async () => {
      reads++
      if (reads >= 3) throw new Error('room_unavailable')
      return [request('pending')]
    },
  })
  for (let i = 0; i < 8 && goneOverHttp === 0; i++) {
    FakeSocket.all.at(-1)?.drop()
    await tick()
  }
  assert.equal(goneOverHttp, 1)
  assert.ok(httpLists.length >= 1 && httpLists.every((n) => n === 1))

  // Abort stops following.
  FakeSocket.all = []
  const stopper = new AbortController()
  followPendingRequests({
    ...base,
    participantToken: 'host',
    signal: stopper.signal,
    onRequests: () => undefined,
    onGone: () => assert.fail('abort is not gone'),
    onForbidden: () => assert.fail('abort is not forbidden'),
  })
  stopper.abort()
  assert.ok(FakeSocket.all[0].closed)
  hostAbort.abort()

  console.log('room-join-events tests passed')
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
