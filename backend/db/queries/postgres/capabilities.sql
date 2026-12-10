-- name: CreateCapability :exec
INSERT INTO capabilities (
    id,
    share_id,
    kind,
    permissions,
    token_hash,
    created_at,
    expires_at,
    uses_left,
    revoked_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetCapabilityByTokenHash :one
SELECT *
FROM capabilities
WHERE token_hash = $1;

-- name: GetCapabilityByID :one
SELECT *
FROM capabilities
WHERE id = $1;

-- name: LockCapabilityByID :one
SELECT *
FROM capabilities
WHERE id = $1
FOR UPDATE;

-- name: RevokeCapability :execrows
UPDATE capabilities
SET revoked_at = sqlc.arg(revoked_at)
WHERE id = sqlc.arg(id)
  AND revoked_at IS NULL;

-- name: DeleteCapabilitiesByShare :exec
DELETE FROM capabilities
WHERE share_id = $1;
