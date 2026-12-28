// Extracted from use-live-room.ts; behavior unchanged.

export const CHUNK_BYTES = 64 * 1024 // Starting DataChannel message size; grows on a fast link
export const MIN_CHUNK_BYTES = 16 * 1024
export const MAX_CHUNK_BYTES = 256 * 1024 // Must stay at or below MAX_INCOMING_CHUNK_BYTES
export const MAX_INCOMING_CHUNK_BYTES = 256 * 1024
export const CHUNK_GROWTH_BYTES = 2 * 1024 * 1024 // Clean send bytes needed before the chunk size doubles
export const HASH_SLICE_BYTES = 8 * 1024 * 1024 // File hashing reads slices, never the whole file at once
export const STALL_TIMEOUT_MS = 20_000 // No buffer drain for this long means the link is dead
export const SLAB_BYTES = 2 * 1024 * 1024
export const BUFFER_HIGH = 2 * 1024 * 1024
export const BUFFER_LOW = 512 * 1024
export const STRIPE_CHANNEL_COUNT = 3 // Additional parallel DataChannels (4 total with primary)
export const STRIPE_CHANNEL_PREFIX = 'clyp-stripe-'
export const STRIPE_THRESHOLD_BYTES = 4 * 1024 * 1024 // Stripe files >= 4 MiB across parallel channels
export const STRIPE_HEADER_BYTES = 12 // 4-byte magic + 8-byte byte offset
export const STRIPE_MAGIC = 0x434c5950 // 'CLYP'
export const OPFS_WRITE_BATCH_BYTES = 512 * 1024 // Batch small incoming chunks before writing to OPFS
export const PROGRESS_UPDATE_INTERVAL_MS = 80 // Smooth UI progress refresh cadence (~12fps)
export const PEER_PROGRESS_ACK_INTERVAL_MS = 120 // Receiver-to-sender progress sync over DataChannel
export const RELAY_PROGRESS_ACK_INTERVAL_MS = 750 // Receiver-to-sender progress sync over signaling (well under rate limit)
export const OPFS_STREAM_THRESHOLD_BYTES = 16 * 1024 * 1024 // Stream to OPFS above 16 MiB for mobile resume
export const HTTP_RELAY_TURN_THRESHOLD_BYTES = 4 * 1024 * 1024 // Auto-switch TURN relays >= 4 MiB to HTTP/2 stream
export const HTTP_RELAY_FALLBACK_DELAY_MS = 6000
export const RESUME_ACK_TIMEOUT_MS = 8000
export const RELAY_READY_TIMEOUT_MS = 8000
export const MAX_AUTO_RETRIES = 12 // Silent auto-resume attempts before a file is marked failed
export const DC_FAILURES_BEFORE_RELAY = 2 // Switch a file to the HTTP relay after repeated WebRTC drops
export const RESEND_DELAY_MS = 1000
export const INCOMING_STALE_MS = 5 * 60_000 // Keep a paused incoming row visible while the sender reconnects
export const ROOM_REJOIN_ATTEMPTS = 60 // Covers the server's 60 s read timeout before we leave the room
export const ICE_RESTART_DELAY_MS = 2000 // Try an ICE restart before rebuilding the peer connection
export const RELAY_READER_RETRY_DELAY_MS = 400 // Wait for a dropped relay reader to release the stream
export const POLL_INTERVAL_MS = 1500
export const PEER_DISCONNECT_GRACE_MS = 5000
export const ROOM_RECONNECT_GRACE_MS = 90_000
// A relay upload moves to a direct LAN/P2P link that opens mid-file only when enough is
// left to be worth it; the receiver resumes from its saved offset (files >= OPFS threshold).
export const RELAY_UPGRADE_MIN_REMAINING_BYTES = 32 * 1024 * 1024
/** How long to wait for a peer's end-to-end key before giving up on it. */
export const PEER_KEY_WAIT_MS = 10_000
export const ENCRYPTION_SETUP_ERROR =
  'Could not set up end-to-end encryption with the other device. Reload the page on both devices.'
