export type ShareStatus = 'pending' | 'active' | 'closed' | 'revoked' | 'expired'

export interface Share {
  id: string
  status: ShareStatus
  created_at: string
  lifetime_seconds: number
  activated_at: string | null
  expires_at: string | null
  upload_deadline: string | null
  pin_set: boolean
}

export type ItemKind = 'file' | 'text'

export interface Item {
  id: string
  share_id: string
  name: string
  kind: ItemKind
  content_type: string
  size: number
  created_at: string
}

export type UploadStatus = 'in_progress' | 'completed' | 'aborted' | 'expired'

export interface Upload {
  id: string
  share_id: string
  name: string
  content_type: string
  size: number
  offset: number
  status: UploadStatus
  deadline: string | null
  created_at: string
}

export type AccessRequestStatus = 'pending' | 'approved' | 'rejected' | 'expired' | 'consumed'

export interface AccessRequest {
  id: string
  status: AccessRequestStatus
  created_at: string
  expires_at: string
  /** Returned only to the requester when the request is created or re-issued. */
  status_token?: string
}

export interface CodeIssue {
  share_id: string
  code: string
  expires_at: string
  requires_approval?: boolean
}

export interface ResolveResult {
  share: { id: string; status: ShareStatus; expires_at: string | null }
  code_expires_at: string
  requires_pin: boolean
  requires_approval: boolean
}

export interface RecipientSession {
  share_id: string
  capability_token: string
  expires_at: string
  permissions: string[]
}

export type LeaseStatus = 'active' | 'completed' | 'released' | 'expired'

export interface DownloadLease {
  id: string
  item_id: string
  status: LeaseStatus
  expires_at: string
}

export interface DownloadClaim {
  lease: DownloadLease
  item: Item
  download_url: string
}

export interface CreateShareResponse {
  share: Share
  management_token: string
  management_token_expires_at: string
  recovery_hash: string
}

export interface RecoveryBundleResponse {
  share_id: string
  management_token_expires_at: string
  recovery_hash: string
}

export interface LiveRoom {
  id: string
  code?: string
  mode?: 'session' | 'quick_send'
  expires_at: string
}

export interface RoomCreatedResponse {
  room: LiveRoom
  participant_id: string
  participant_token: string
}

export interface RoomJoinRequest {
  id: string
  room_id: string
  status: 'pending' | 'approved' | 'rejected' | 'expired'
  mode?: 'session' | 'quick_send'
  requester_name?: string
  created_at: string
  expires_at: string
}

export interface RoomJoinResponse {
  request: RoomJoinRequest
  status_token: string
  participant_token: string
}

export interface RoomTicket {
  ticket: { token: string; expires_at: string }
}

export interface RoomICEServers {
  ice_servers: Array<{ urls: string[]; username?: string; credential?: string }>
}

export interface RoomParticipant {
  id: string
}
