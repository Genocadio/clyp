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
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetItem :one
SELECT *
FROM items
WHERE id = $1;

-- name: FindServerFileByHash :one
SELECT *
FROM items
WHERE share_id = $1
  AND sha256 = $2
  AND size = $3
  AND kind = 'file'
  AND storage_key <> ''
ORDER BY created_at ASC, id ASC
LIMIT 1;

-- name: ListItemsByShare :many
SELECT *
FROM items
WHERE share_id = $1
ORDER BY created_at ASC, id ASC;

-- name: DeleteItemsByShare :exec
DELETE FROM items
WHERE share_id = $1;
