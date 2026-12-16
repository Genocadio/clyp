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
    created_at,
    sha256
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetItem :one
SELECT *
FROM items
WHERE id = ?;

-- name: FindServerFileByHash :one
SELECT *
FROM items
WHERE share_id = ?
  AND sha256 = ?
  AND size = ?
  AND kind = 'file'
  AND storage_key <> ''
ORDER BY created_at ASC, id ASC
LIMIT 1;

-- name: ListItemsByShare :many
SELECT *
FROM items
WHERE share_id = ?
ORDER BY created_at ASC, id ASC;

-- name: DeleteItemsByShare :exec
DELETE FROM items
WHERE share_id = ?;
