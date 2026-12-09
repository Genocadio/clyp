-- name: CreateShare :exec
INSERT INTO shares (
    id,
    status,
    version,
    created_at,
    updated_at,
    upload_deadline,
    requested_lifetime,
    pin_hash,
    require_approval,
    download_limit,
    downloads_used,
    activated_at,
    expires_at,
    max_expires_at,
    terminated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15);

-- name: GetShare :one
SELECT *
FROM shares
WHERE id = $1;

-- name: UpdateShare :execrows
UPDATE shares
SET status = sqlc.arg(status),
    version = sqlc.arg(new_version),
    updated_at = sqlc.arg(updated_at),
    requested_lifetime = sqlc.arg(requested_lifetime),
    pin_hash = sqlc.arg(pin_hash),
    require_approval = sqlc.arg(require_approval),
    download_limit = sqlc.arg(download_limit),
    downloads_used = sqlc.arg(downloads_used),
    activated_at = sqlc.arg(activated_at),
    expires_at = sqlc.arg(expires_at),
    max_expires_at = sqlc.arg(max_expires_at),
    terminated_at = sqlc.arg(terminated_at)
WHERE id = sqlc.arg(id)
  AND version = sqlc.arg(expected_version);

-- name: ListExpiredShares :many
SELECT *
FROM shares
WHERE status = 'ACTIVE'
  AND expires_at IS NOT NULL
  AND expires_at <= sqlc.arg(expires_at)
ORDER BY expires_at ASC
LIMIT sqlc.arg(row_limit);

-- name: LockShare :one
SELECT *
FROM shares
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: ListPendingSharesPastDeadline :many
SELECT *
FROM shares
WHERE status IN ('CREATED', 'UPLOADING')
  AND upload_deadline <= sqlc.arg(upload_deadline)
ORDER BY upload_deadline ASC
LIMIT sqlc.arg(row_limit);

-- name: ListDeletionPendingShares :many
SELECT *
FROM shares
WHERE status IN ('EXPIRED', 'DELETED')
  AND (
    EXISTS (SELECT 1 FROM items WHERE items.share_id = shares.id)
    OR EXISTS (SELECT 1 FROM direct_items WHERE direct_items.share_id = shares.id)
    OR EXISTS (SELECT 1 FROM uploads WHERE uploads.share_id = shares.id)
    OR EXISTS (SELECT 1 FROM capabilities WHERE capabilities.share_id = shares.id)
    OR EXISTS (SELECT 1 FROM access_codes WHERE access_codes.share_id = shares.id)
    OR EXISTS (SELECT 1 FROM access_requests WHERE access_requests.share_id = shares.id)
    OR EXISTS (SELECT 1 FROM delivery_reservations WHERE delivery_reservations.share_id = shares.id)
  )
ORDER BY updated_at ASC, id ASC
LIMIT sqlc.arg(row_limit);
