-- name: CreateDirectItem :exec
INSERT INTO direct_items (
    id,
    share_id,
    transfer_id,
    name,
    content_type,
    size,
    sha256,
    recipient_capability_id,
    created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetDirectItem :one
SELECT *
FROM direct_items
WHERE id = $1;

-- name: GetDirectItemByTransferID :one
SELECT *
FROM direct_items
WHERE transfer_id = $1;

-- name: ListDirectItemsByShare :many
SELECT *
FROM direct_items
WHERE share_id = $1
ORDER BY created_at ASC, id ASC;

-- name: DeleteDirectItemsByShare :exec
DELETE FROM direct_items
WHERE share_id = $1;
