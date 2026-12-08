-- name: CreateItem :exec
INSERT INTO items (
    id,
    share_id,
    kind,
    name,
    content_type,
    size,
    storage_key,
    text_content,
    created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetItem :one
SELECT *
FROM items
WHERE id = ?;

-- name: ListItemsByShare :many
SELECT *
FROM items
WHERE share_id = ?
ORDER BY created_at ASC, id ASC;

-- name: DeleteItemsByShare :exec
DELETE FROM items
WHERE share_id = ?;
