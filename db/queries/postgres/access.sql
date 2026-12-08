-- name: CreateAccessCode :exec
INSERT INTO access_codes (
    id,
    share_id,
    key_version,
    lookup_hash,
    created_at,
    expires_at,
    revoked_at
) VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetAccessCodeByID :one
SELECT *
FROM access_codes
WHERE id = $1;

-- name: GetAccessCodeByLookup :one
SELECT *
FROM access_codes
WHERE lookup_hash = $1;

-- name: RevokeAccessCode :execrows
UPDATE access_codes
SET revoked_at = sqlc.arg(revoked_at)
WHERE id = sqlc.arg(id)
  AND revoked_at IS NULL;

-- name: DeleteAccessCodesByShare :exec
DELETE FROM access_codes
WHERE share_id = $1;

-- name: ListExpiredAccessCodes :many
SELECT *
FROM access_codes
WHERE expires_at <= sqlc.arg(expires_at)
ORDER BY expires_at ASC
LIMIT sqlc.arg(row_limit);

-- name: CreateAccessRequest :exec
INSERT INTO access_requests (
    id,
    share_id,
    code_id,
    status,
    created_at,
    expires_at,
    decided_at,
    consumed_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetAccessRequest :one
SELECT *
FROM access_requests
WHERE id = $1;

-- name: GetOpenAccessRequestByCode :one
SELECT *
FROM access_requests
WHERE code_id = sqlc.arg(code_id)
  AND status IN ('PENDING', 'APPROVED')
  AND expires_at > sqlc.arg(expires_at)
ORDER BY created_at DESC
LIMIT 1;

-- name: ApproveAccessRequest :execrows
UPDATE access_requests
SET status = 'APPROVED',
    decided_at = sqlc.arg(decided_at)
WHERE id = sqlc.arg(id)
  AND status = 'PENDING';

-- name: RejectAccessRequest :execrows
UPDATE access_requests
SET status = 'REJECTED',
    decided_at = sqlc.arg(decided_at)
WHERE id = sqlc.arg(id)
  AND status = 'PENDING';

-- name: ConsumeAccessRequest :execrows
UPDATE access_requests
SET status = 'CONSUMED',
    consumed_at = sqlc.arg(consumed_at)
WHERE id = sqlc.arg(id)
  AND status = 'APPROVED';

-- name: ExpireAccessRequest :execrows
UPDATE access_requests
SET status = 'EXPIRED'
WHERE id = sqlc.arg(id)
  AND status IN ('PENDING', 'APPROVED');

-- name: DeleteAccessRequestsByShare :exec
DELETE FROM access_requests
WHERE share_id = $1;

-- name: ListExpiredAccessRequests :many
SELECT *
FROM access_requests
WHERE status IN ('PENDING', 'APPROVED')
  AND expires_at <= sqlc.arg(expires_at)
ORDER BY expires_at ASC
LIMIT sqlc.arg(row_limit);

-- name: DeleteAccessCode :execrows
DELETE FROM access_codes
WHERE id = sqlc.arg(id);
