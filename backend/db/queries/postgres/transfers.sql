-- name: CreateTransferSession :exec
INSERT INTO transfer_sessions (
    id, share_id, owner_capability_id, recipient_capability_id, route, relay_only,
    state, created_at, updated_at, expires_at, file_name, file_content_type,
    file_size, file_sha256, direct_item_id, fallback_upload_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16
);

-- name: GetTransferSession :one
SELECT id, share_id, owner_capability_id, COALESCE(recipient_capability_id, '') AS recipient_capability_id,
       route, relay_only, state, created_at, updated_at, expires_at, file_name,
       file_content_type, file_size, file_sha256, COALESCE(direct_item_id, '') AS direct_item_id,
       COALESCE(fallback_upload_id, '') AS fallback_upload_id
FROM transfer_sessions
WHERE id = $1;

-- name: LockTransferSession :one
SELECT id, share_id, owner_capability_id, COALESCE(recipient_capability_id, '') AS recipient_capability_id,
       route, relay_only, state, created_at, updated_at, expires_at, file_name,
       file_content_type, file_size, file_sha256, COALESCE(direct_item_id, '') AS direct_item_id,
       COALESCE(fallback_upload_id, '') AS fallback_upload_id
FROM transfer_sessions
WHERE id = $1
FOR UPDATE;

-- name: ListUnexpiredTransferSessions :many
SELECT id, share_id, owner_capability_id, COALESCE(recipient_capability_id, '') AS recipient_capability_id,
       route, relay_only, state, created_at, updated_at, expires_at, file_name,
       file_content_type, file_size, file_sha256, COALESCE(direct_item_id, '') AS direct_item_id,
       COALESCE(fallback_upload_id, '') AS fallback_upload_id
FROM transfer_sessions
WHERE expires_at > sqlc.arg(now)
ORDER BY created_at ASC;

-- name: UpdateTransferSession :execrows
UPDATE transfer_sessions
SET recipient_capability_id = sqlc.arg(recipient_capability_id),
    route = sqlc.arg(route),
    relay_only = sqlc.arg(relay_only),
    state = sqlc.arg(state),
    updated_at = sqlc.arg(updated_at),
    expires_at = sqlc.arg(expires_at),
    file_name = sqlc.arg(file_name),
    file_content_type = sqlc.arg(file_content_type),
    file_size = sqlc.arg(file_size),
    file_sha256 = sqlc.arg(file_sha256),
    direct_item_id = sqlc.arg(direct_item_id),
    fallback_upload_id = sqlc.arg(fallback_upload_id)
WHERE id = sqlc.arg(id);

-- name: CreateTransferJoinRequest :exec
INSERT INTO transfer_join_requests (
    id, transfer_id, capability_id, status, created_at, expires_at, decided_at
) VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetTransferJoinRequest :one
SELECT id, transfer_id, capability_id, status, created_at, expires_at, decided_at
FROM transfer_join_requests
WHERE transfer_id = sqlc.arg(transfer_id) AND id = sqlc.arg(id);

-- name: LockTransferJoinRequest :one
SELECT id, transfer_id, capability_id, status, created_at, expires_at, decided_at
FROM transfer_join_requests
WHERE transfer_id = sqlc.arg(transfer_id) AND id = sqlc.arg(id)
FOR UPDATE;

-- name: GetTransferJoinRequestByCapability :one
SELECT id, transfer_id, capability_id, status, created_at, expires_at, decided_at
FROM transfer_join_requests
WHERE transfer_id = sqlc.arg(transfer_id) AND capability_id = sqlc.arg(capability_id);

-- name: ListPendingTransferJoinRequests :many
SELECT id, transfer_id, capability_id, status, created_at, expires_at, decided_at
FROM transfer_join_requests
WHERE transfer_id = sqlc.arg(transfer_id)
  AND status = 'pending'
  AND expires_at > sqlc.arg(now)
ORDER BY created_at ASC, id ASC;

-- name: CountTransferJoinRequests :one
SELECT COUNT(*)
FROM transfer_join_requests
WHERE transfer_id = sqlc.arg(transfer_id);

-- name: UpdateTransferJoinRequest :execrows
UPDATE transfer_join_requests
SET status = sqlc.arg(status),
    decided_at = sqlc.arg(decided_at)
WHERE transfer_id = sqlc.arg(transfer_id)
  AND id = sqlc.arg(id)
  AND status = sqlc.arg(expected_status);

-- name: ExpirePendingTransferJoinRequests :exec
UPDATE transfer_join_requests
SET status = 'expired',
    decided_at = sqlc.arg(now)
WHERE transfer_id = sqlc.arg(transfer_id)
  AND status = 'pending'
  AND expires_at <= sqlc.arg(now);

-- name: CreateTransferTicket :exec
INSERT INTO transfer_tickets (
    token_hash, transfer_id, capability_id, share_id, parent_token_hash, role, kind, permission,
    expires_at, consumed_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULL);

-- name: ConsumeTransferTicket :one
UPDATE transfer_tickets
SET consumed_at = sqlc.arg(consumed_at)
WHERE token_hash = sqlc.arg(token_hash)
  AND consumed_at IS NULL
  AND expires_at > sqlc.arg(consumed_at)
RETURNING token_hash, transfer_id, capability_id, share_id, parent_token_hash, role, kind,
          permission, expires_at, consumed_at;

-- name: DeleteExpiredTransferTickets :exec
DELETE FROM transfer_tickets
WHERE expires_at <= sqlc.arg(now)
  AND consumed_at IS NOT NULL;
