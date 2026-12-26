import { sdpFingerprint as dtlsFingerprintHex } from '@/lib/offline-signal'
import {
  canUseE2ee,
  commitPublicKey,
  derivePeerSession,
  generateRoomKeyPair,
  signFingerprint,
  verifyFingerprint,
  verifyKeyCommitment,
  type PeerSession,
  type RoomKeyPair,
} from '@/lib/room-e2ee'
import { ENCRYPTION_SETUP_ERROR, PEER_KEY_WAIT_MS } from './constants'
import type { PeerSecurity, RoomSignal } from './types'

export interface PeerSecurityControllerOptions {
  roomID: string
  allowPlain: boolean
  isActive: () => boolean
  sendSignal: (signal: Omit<RoomSignal, 'from'>) => void
  onPeerSecurity: (participantID: string, security: PeerSecurity | null) => void
  onEncryptionError: (message: string) => void
  /** Override wait timeout for tests. */
  keyWaitMs?: number
  /** Override key generation for tests. */
  keyPairPromise?: Promise<RoomKeyPair | null>
}

interface SessionEntry {
  publicKey: string
  session: Promise<PeerSession | null>
  confirmed: boolean
  whenConfirmed: Promise<void>
  confirm: () => void
}

/**
 * Manages per-tab ECDH P-256 key exchange with SHA-256 commit-then-reveal
 * (`key_commit` -> `key`), SAS emoji derivation, key pinning + change
 * confirmation, and DTLS fingerprint HMAC binding for a live room.
 */
export class PeerSecurityController {
  private readonly roomID: string
  private readonly allowPlain: boolean
  private readonly isActive: () => boolean
  private readonly sendSignal: (signal: Omit<RoomSignal, 'from'>) => void
  private readonly onPeerSecurity: (participantID: string, security: PeerSecurity | null) => void
  private readonly onEncryptionError: (message: string) => void
  private readonly keyWaitMs: number
  private readonly keyPairPromise: Promise<RoomKeyPair | null>
  private readonly commitPromise: Promise<string | null>

  private readonly commitSent = new Set<string>()
  private readonly keyRevealed = new Set<string>()
  private readonly remoteCommits = new Map<string, string>()
  private readonly peerSessions = new Map<string, SessionEntry>()
  private readonly peerKeyWaiters = new Map<string, Set<() => void>>()

  constructor(options: PeerSecurityControllerOptions) {
    this.roomID = options.roomID
    this.allowPlain = options.allowPlain
    this.isActive = options.isActive
    this.sendSignal = options.sendSignal
    this.onPeerSecurity = options.onPeerSecurity
    this.onEncryptionError = options.onEncryptionError
    this.keyWaitMs = options.keyWaitMs ?? PEER_KEY_WAIT_MS
    this.keyPairPromise =
      options.keyPairPromise ??
      (canUseE2ee() ? generateRoomKeyPair().catch(() => null) : Promise.resolve(null))
    this.commitPromise = this.keyPairPromise.then((pair) =>
      pair ? commitPublicKey(pair.publicKey, this.roomID).catch(() => null) : null,
    )
  }

  /** Starts (or re-runs after reconnect) commit-then-reveal with `peerID`. */
  async initiateWithPeer(peerID: string): Promise<void> {
    this.commitSent.delete(peerID)
    this.keyRevealed.delete(peerID)
    const [keyPair, commit] = await Promise.all([this.keyPairPromise, this.commitPromise])
    if (!this.isActive()) return
    if (!keyPair || !commit) {
      this.commitSent.add(peerID)
      this.keyRevealed.add(peerID)
      this.sendSignal({ type: 'key_commit', to: peerID, key: 'none' })
      this.sendSignal({ type: 'key', to: peerID, key: 'none' })
      return
    }
    this.commitSent.add(peerID)
    this.sendSignal({ type: 'key_commit', to: peerID, key: commit })
    if (this.remoteCommits.has(peerID)) {
      this.revealOwnKey(peerID, keyPair.publicKey)
    }
  }

  /** Records a peer's key commitment and reveals our own key once both sides committed. */
  async handlePeerCommit(from: string, commitment: string): Promise<void> {
    this.remoteCommits.set(from, commitment)
    const [keyPair, commit] = await Promise.all([this.keyPairPromise, this.commitPromise])
    if (!this.isActive()) return
    if (!keyPair || !commit) {
      if (!this.commitSent.has(from)) {
        this.commitSent.add(from)
        this.sendSignal({ type: 'key_commit', to: from, key: 'none' })
      }
      if (!this.keyRevealed.has(from)) {
        this.keyRevealed.add(from)
        this.sendSignal({ type: 'key', to: from, key: 'none' })
      }
      return
    }
    if (!this.commitSent.has(from)) {
      this.commitSent.add(from)
      this.sendSignal({ type: 'key_commit', to: from, key: commit })
    }
    this.revealOwnKey(from, keyPair.publicKey)
  }

  private revealOwnKey(to: string, publicKey: string) {
    this.keyRevealed.add(to)
    this.sendSignal({ type: 'key', to, key: publicKey })
  }

  /** Verifies a revealed key against the peer's prior commitment and derives the session. */
  handlePeerKey(from: string, key: string): void {
    const previous = this.peerSessions.get(from)
    if (previous?.publicKey === key) return

    const expectedCommit = this.remoteCommits.get(from)
    const session: Promise<PeerSession | null> =
      key === 'none'
        ? Promise.resolve(null)
        : (async () => {
            // Require a matching SHA-256 commitment received before the key reveal.
            if (!expectedCommit || !(await verifyKeyCommitment(key, this.roomID, expectedCommit))) {
              return null
            }
            const own = await this.keyPairPromise
            if (!own) return null
            return derivePeerSession(own, key, this.roomID)
          })().catch(() => null)

    const changed = previous !== undefined
    let confirm: () => void = () => undefined
    const whenConfirmed = changed ? new Promise<void>((resolve) => { confirm = resolve }) : Promise.resolve()
    const entry: SessionEntry = {
      publicKey: key,
      session,
      confirmed: !changed,
      whenConfirmed,
      confirm: () => undefined,
    }
    entry.confirm = () => {
      entry.confirmed = true
      confirm()
    }
    this.peerSessions.set(from, entry)
    void session.then((resolved) => {
      if (!this.isActive() || this.peerSessions.get(from) !== entry) return
      const security: PeerSecurity = resolved
        ? { encrypted: true, sas: resolved.sas, keyChanged: changed }
        : { encrypted: false, reason: this.allowPlain && key === 'none' ? 'plain-http' : 'failed' }
      this.onPeerSecurity(from, security)
    })
    for (const notify of this.peerKeyWaiters.get(from) ?? []) notify()
    this.peerKeyWaiters.delete(from)
  }

  confirmPeerKey(participantID: string): boolean {
    const entry = this.peerSessions.get(participantID)
    if (!entry || entry.confirmed) return false
    entry.confirm()
    return true
  }

  forgetPeer(participantID: string): void {
    this.commitSent.delete(participantID)
    this.keyRevealed.delete(participantID)
    this.remoteCommits.delete(participantID)
    this.peerSessions.delete(participantID)
    this.onPeerSecurity(participantID, null)
  }

  /** Clears transient per-connection exchange flags when a peer disconnects temporarily. */
  resetConnectionState(participantID: string): void {
    this.commitSent.delete(participantID)
    this.keyRevealed.delete(participantID)
    this.remoteCommits.delete(participantID)
  }

  async hasEncryptedSession(participantID: string): Promise<boolean> {
    return Boolean(await this.peerSessions.get(participantID)?.session)
  }

  /** End-to-end session with a peer, waiting briefly for its committed key reveal. */
  async getPeerSession(participantID: string): Promise<PeerSession | null> {
    if (!this.peerSessions.has(participantID)) {
      await new Promise<void>((resolve) => {
        const waiters = this.peerKeyWaiters.get(participantID) ?? new Set<() => void>()
        this.peerKeyWaiters.set(participantID, waiters)
        const done = () => {
          clearTimeout(timer)
          waiters.delete(done)
          resolve()
        }
        const timer = setTimeout(done, this.keyWaitMs)
        waiters.add(done)
      })
    }
    return (await this.peerSessions.get(participantID)?.session) ?? null
  }

  /** Session for sending/accepting files: waits until a changed key is confirmed by the user. */
  async getConfirmedSession(participantID: string): Promise<PeerSession | null> {
    const session = await this.getPeerSession(participantID)
    const entry = this.peerSessions.get(participantID)
    if (session && entry && !entry.confirmed) {
      await entry.whenConfirmed
      return this.peerSessions.get(participantID) === entry && this.isActive() ? session : null
    }
    return session
  }

  /** Sends an offer/answer carrying an HMAC binding its DTLS fingerprint to the E2EE key. */
  async sendDescription(type: 'offer' | 'answer', to: string, sdp: string): Promise<boolean> {
    const session = await this.getPeerSession(to)
    if (!session && !this.allowPlain) {
      this.onEncryptionError(ENCRYPTION_SETUP_ERROR)
      return false
    }
    const fingerprint = dtlsFingerprintHex(sdp)
    const auth = session && fingerprint ? await signFingerprint(session, fingerprint) : undefined
    if (!this.isActive()) return false
    this.sendSignal(auth ? { type, to, sdp, auth } : { type, to, sdp })
    return true
  }

  /** True when an offer/answer comes from the device whose committed key the emoji show. */
  async descriptionTrusted(from: string, sdp: string, auth: string | undefined): Promise<boolean> {
    const session = await this.getPeerSession(from)
    if (!session) return this.allowPlain && !(await this.hasEncryptedSession(from))
    if (this.peerSessions.get(from)?.confirmed === false) return false
    const fingerprint = dtlsFingerprintHex(sdp)
    return Boolean(fingerprint && auth && (await verifyFingerprint(session, fingerprint, auth)))
  }
}
