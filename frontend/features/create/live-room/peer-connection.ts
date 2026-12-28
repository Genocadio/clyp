import {
  HTTP_RELAY_FALLBACK_DELAY_MS,
  ICE_RESTART_DELAY_MS,
  PEER_DISCONNECT_GRACE_MS,
  POLL_INTERVAL_MS,
  STRIPE_CHANNEL_COUNT,
  STRIPE_CHANNEL_PREFIX,
} from './constants'
import type { PeerSecurityController } from './peer-security-controller'
import { webrtcModeLabel } from './transport'
import type { PeerState, RoomSignal, TransferTelemetry } from './types'
import { sdpFingerprint } from './utils'

export interface PeerConnectionManagerOptions {
  isActive: () => boolean
  getSelfID: () => string | null
  getIceServers: () => RTCIceServer[]
  isSocketOpen: () => boolean
  security: PeerSecurityController
  sendSignal: (signal: Omit<RoomSignal, 'from'>) => void
  reportTransferEvent: (telemetry: TransferTelemetry) => void
  onDataPeerChange: (participantID: string, connected: boolean) => void
  onConnectionError: (message: string) => void
  onSetupDataChannel: (participantID: string, peer: PeerState, channel: RTCDataChannel) => void
  onPeerReadyToSend: (participantID: string, peer: PeerState) => void
}

/**
 * Owns per-peer RTCPeerConnection lifecycles, ICE restarts, candidate
 * buffering, DTLS-authenticated offer/answer handling, and relay fallback timers.
 */
export class PeerConnectionManager {
  private readonly peers = new Map<string, PeerState>()

  constructor(private readonly opts: PeerConnectionManagerOptions) {}

  get(participantID: string): PeerState | undefined {
    return this.peers.get(participantID)
  }

  entries(): IterableIterator<[string, PeerState]> {
    return this.peers.entries()
  }

  close(participantID: string): void {
    const peer = this.peers.get(participantID)
    if (!peer) return
    this.peers.delete(participantID)
    if (peer.disconnectTimer !== undefined) window.clearTimeout(peer.disconnectTimer)
    if (peer.relayFallbackTimer !== undefined) window.clearTimeout(peer.relayFallbackTimer)
    this.opts.onDataPeerChange(participantID, false)
    peer.stripeIncomingHandler = undefined
    for (const stripe of peer.stripeChannels) {
      try {
        stripe.close()
      } catch {
        // Ignore close errors on already-closed channels.
      }
    }
    peer.stripeChannels = []
    peer.channel?.close()
    peer.connection.close()
  }

  closeAll(): void {
    for (const participantID of Array.from(this.peers.keys())) {
      this.close(participantID)
    }
  }

  restart(participantID: string, peer: PeerState, reportFailure = false): void {
    if (!this.opts.isActive() || this.peers.get(participantID) !== peer) return
    if (reportFailure) {
      this.opts.onConnectionError('Direct connection failed. Reconnecting…')
    }
    this.close(participantID)
    const selfID = this.opts.getSelfID()
    if (selfID && selfID < participantID) {
      window.setTimeout(() => {
        if (!this.opts.isActive() || !this.opts.isSocketOpen() || this.peers.has(participantID)) return
        this.ensure(participantID)
      }, POLL_INTERVAL_MS)
    }
  }

  private tryIceRestart(participantID: string, peer: PeerState): boolean {
    const selfID = this.opts.getSelfID()
    if (!this.opts.isActive() || !selfID || selfID >= participantID) return false
    const connection = peer.connection
    if (connection.connectionState === 'closed' || connection.signalingState === 'closed') return false
    if (connection.signalingState !== 'stable') return false
    peer.iceRestarted = true
    try {
      connection.restartIce()
    } catch {
      return false
    }
    this.opts.reportTransferEvent({
      event: 'ice_restart',
      mode: webrtcModeLabel(peer.transportPath),
      peer_id: participantID,
    })
    void connection
      .createOffer({ iceRestart: true })
      .then((offer) => connection.setLocalDescription(offer))
      .then(() => {
        if (this.peers.get(participantID) !== peer) return
        const description = connection.localDescription
        if (description?.sdp) return this.opts.security.sendDescription('offer', participantID, description.sdp)
      })
      .catch(() => this.restart(participantID, peer))
    return true
  }

  ensure(participantID: string): PeerState | undefined {
    const selfID = this.opts.getSelfID()
    if (!this.opts.isActive() || !selfID || participantID === selfID) return
    const existing = this.peers.get(participantID)
    if (existing) return existing

    const connection = new RTCPeerConnection({ iceServers: this.opts.getIceServers() })
    const peer: PeerState = {
      connection,
      stripeChannels: [],
      candidates: [],
      sendLock: false,
      httpRelayFallback: false,
      transportPath: 'unknown',
    }
    this.peers.set(participantID, peer)

    peer.relayFallbackTimer = window.setTimeout(() => {
      peer.relayFallbackTimer = undefined
      if (!this.opts.isActive() || this.peers.get(participantID) !== peer) return
      if (peer.channel?.readyState !== 'open' && this.opts.isSocketOpen()) {
        peer.httpRelayFallback = true
        peer.fallbackReason = 'dc_timeout'
        this.opts.reportTransferEvent({
          event: 'fallback',
          mode: 'http_relay',
          peer_id: participantID,
          reason: 'dc_timeout',
        })
        this.opts.onDataPeerChange(participantID, true)
        this.opts.onPeerReadyToSend(participantID, peer)
      }
    }, HTTP_RELAY_FALLBACK_DELAY_MS)

    connection.onicecandidate = (event) => {
      if (event.candidate) {
        this.opts.sendSignal({ type: 'candidate', to: participantID, candidate: event.candidate.toJSON() })
      }
    }
    connection.ondatachannel = (event) => this.opts.onSetupDataChannel(participantID, peer, event.channel)

    let failureHandled = false
    const handleFailure = () => {
      if (failureHandled || this.peers.get(participantID) !== peer) return
      failureHandled = true
      if (this.opts.isSocketOpen()) {
        peer.httpRelayFallback = true
        peer.fallbackReason = 'ice_failed'
        this.opts.reportTransferEvent({
          event: 'fallback',
          mode: 'http_relay',
          peer_id: participantID,
          reason: 'ice_failed',
        })
        this.opts.onDataPeerChange(participantID, true)
        this.opts.onPeerReadyToSend(participantID, peer)
      } else {
        this.opts.reportTransferEvent({
          event: 'failed',
          mode: webrtcModeLabel(peer.transportPath),
          peer_id: participantID,
          reason: 'ice_failed_no_ws',
        })
        this.restart(participantID, peer, true)
      }
    }

    connection.oniceconnectionstatechange = () => {
      if (connection.iceConnectionState === 'failed') handleFailure()
    }
    connection.onconnectionstatechange = () => {
      if (this.peers.get(participantID) !== peer) return
      if (connection.connectionState === 'connected') {
        if (peer.disconnectTimer !== undefined) {
          window.clearTimeout(peer.disconnectTimer)
          peer.disconnectTimer = undefined
        }
        peer.iceRestarted = false
        return
      }
      if (connection.connectionState === 'failed') {
        handleFailure()
        return
      }
      if (connection.connectionState === 'disconnected' && peer.disconnectTimer === undefined) {
        peer.disconnectTimer = window.setTimeout(() => {
          peer.disconnectTimer = undefined
          if (this.peers.get(participantID) !== peer || connection.connectionState !== 'disconnected') return
          if (!peer.iceRestarted && this.tryIceRestart(participantID, peer)) {
            peer.disconnectTimer = window.setTimeout(() => {
              peer.disconnectTimer = undefined
              if (this.peers.get(participantID) === peer && connection.connectionState !== 'connected') {
                this.restart(participantID, peer)
              }
            }, PEER_DISCONNECT_GRACE_MS)
            return
          }
          this.restart(participantID, peer)
        }, ICE_RESTART_DELAY_MS)
      }
    }

    if (selfID < participantID) {
      const channel = connection.createDataChannel('clyp-transfer', { ordered: true })
      this.opts.onSetupDataChannel(participantID, peer, channel)
      for (let i = 0; i < STRIPE_CHANNEL_COUNT; i++) {
        const stripe = connection.createDataChannel(`${STRIPE_CHANNEL_PREFIX}${i}`, { ordered: true })
        this.opts.onSetupDataChannel(participantID, peer, stripe)
      }
      void connection
        .createOffer()
        .then((offer) => connection.setLocalDescription(offer))
        .then(() => {
          if (connection.localDescription?.sdp) {
            return this.opts.security.sendDescription('offer', participantID, connection.localDescription.sdp)
          }
        })
        .catch(() => {
          this.opts.onConnectionError('Could not negotiate a peer connection.')
          this.restart(participantID, peer)
        })
    }
    return peer
  }

  /** Applies an incoming offer, answer, or ICE candidate after DTLS authentication checks. */
  async handleSignal(message: RoomSignal): Promise<void> {
    const from = message.from
    if (!from) return
    if ((message.type === 'offer' || message.type === 'answer') && message.sdp) {
      if (!(await this.opts.security.descriptionTrusted(from, message.sdp, message.auth))) {
        this.opts.reportTransferEvent({
          event: 'failed',
          mode: 'webrtc_unknown',
          peer_id: from,
          reason: 'dtls_auth_failed',
        })
        const untrusted = this.peers.get(from)
        if (untrusted) {
          untrusted.httpRelayFallback = true
          untrusted.fallbackReason = 'no_direct_link'
          this.opts.onDataPeerChange(from, true)
          this.opts.onPeerReadyToSend(from, untrusted)
        }
        return
      }
    }
    const currentPeer = this.peers.get(from)
    if (message.type === 'offer' && message.sdp && currentPeer) {
      const localFingerprint = sdpFingerprint(currentPeer.connection.localDescription?.sdp ?? '')
      const offerFingerprint = sdpFingerprint(message.sdp)
      const sameConnection = !localFingerprint || !offerFingerprint || localFingerprint === offerFingerprint
      if (['failed', 'closed'].includes(currentPeer.connection.connectionState) || !sameConnection) {
        this.close(from)
      }
    }
    const peer = this.ensure(from)
    if (!peer) return
    if (message.type === 'offer' && message.sdp) {
      await peer.connection.setRemoteDescription({ type: 'offer', sdp: message.sdp })
      for (const candidate of peer.candidates.splice(0)) await peer.connection.addIceCandidate(candidate)
      const answer = await peer.connection.createAnswer()
      await peer.connection.setLocalDescription(answer)
      if (peer.connection.localDescription?.sdp) {
        await this.opts.security.sendDescription('answer', from, peer.connection.localDescription.sdp)
      }
    } else if (message.type === 'answer' && message.sdp) {
      await peer.connection.setRemoteDescription({ type: 'answer', sdp: message.sdp })
      for (const candidate of peer.candidates.splice(0)) await peer.connection.addIceCandidate(candidate)
    } else if (message.type === 'candidate' && message.candidate) {
      if (peer.connection.remoteDescription) await peer.connection.addIceCandidate(message.candidate)
      else peer.candidates.push(message.candidate)
    }
  }
}
