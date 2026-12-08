-- name: CreateDownloadLease :exec
INSERT INTO download_leases (
    id,
    share_id,
    item_id,
    capability_id,
    status,
    created_at,
    expires_at,
    completed_at,
    released_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetDownloadLease :one
SELECT *
FROM download_leases
WHERE id = $1;

-- name: CountActiveDownloadLeases :one
SELECT COUNT(*)
FROM download_leases
WHERE share_id = sqlc.arg(share_id)
  AND status = 'ACTIVE'
  AND expires_at > sqlc.arg(now);

-- name: CompleteDownloadLease :execrows
UPDATE download_leases
SET status = 'COMPLETED',
    completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id)
  AND status = 'ACTIVE';

-- name: ReleaseDownloadLease :execrows
UPDATE download_leases
SET status = 'RELEASED',
    released_at = sqlc.arg(released_at)
WHERE id = sqlc.arg(id)
  AND status = 'ACTIVE';

-- name: ExpireDownloadLease :execrows
UPDATE download_leases
SET status = 'EXPIRED'
WHERE id = sqlc.arg(id)
  AND status = 'ACTIVE';

-- name: DeleteDownloadLeasesByShare :exec
DELETE FROM download_leases
WHERE share_id = $1;

-- name: ListExpiredDownloadLeases :many
SELECT *
FROM download_leases
WHERE status = 'ACTIVE'
  AND expires_at <= sqlc.arg(expires_at)
ORDER BY expires_at ASC
LIMIT sqlc.arg(row_limit);
