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
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetDirectItem :one
SELECT *
FROM direct_items
WHERE id = ?;

-- name: GetDirectItemByTransferID :one
SELECT *
FROM direct_items
WHERE transfer_id = ?;

-- name: ListDirectItemsByShare :many
SELECT *
FROM direct_items
WHERE share_id = ?
ORDER BY created_at ASC, id ASC;

-- name: DeleteDirectItemsByShare :exec
DELETE FROM direct_items
WHERE share_id = ?;
