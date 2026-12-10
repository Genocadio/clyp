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
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetCapabilityByTokenHash :one
SELECT *
FROM capabilities
WHERE token_hash = ?;

-- name: GetCapabilityByID :one
SELECT *
FROM capabilities
WHERE id = ?;

-- name: LockCapabilityByID :one
SELECT *
FROM capabilities
WHERE id = ?;

-- name: RevokeCapability :execrows
UPDATE capabilities
SET revoked_at = sqlc.arg(revoked_at)
WHERE id = sqlc.arg(id)
  AND revoked_at IS NULL;

-- name: DeleteCapabilitiesByShare :exec
DELETE FROM capabilities
WHERE share_id = ?;
