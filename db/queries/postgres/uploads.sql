-- name: CreateUpload :exec
INSERT INTO uploads (
    id,
    share_id,
    name,
    content_type,
    size,
    uploaded_bytes,
    storage_key,
    status,
    item_id,
    created_at,
    updated_at,
    completed_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetUpload :one
SELECT *
FROM uploads
WHERE id = $1;

-- name: ListUploadsByShare :many
SELECT *
FROM uploads
WHERE share_id = $1
ORDER BY created_at ASC, id ASC;

-- name: UpdateUploadProgress :execrows
UPDATE uploads
SET uploaded_bytes = sqlc.arg(uploaded_bytes),
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND status = 'IN_PROGRESS';

-- name: CompleteUpload :execrows
UPDATE uploads
SET status = 'COMPLETED',
    uploaded_bytes = size,
    item_id = sqlc.arg(item_id),
    updated_at = sqlc.arg(updated_at),
    completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id)
  AND status = 'IN_PROGRESS';

-- name: AbortUpload :execrows
UPDATE uploads
SET status = 'ABORTED',
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND status = 'IN_PROGRESS';

-- name: DeleteUploadsByShare :exec
DELETE FROM uploads
WHERE share_id = $1;

-- name: ListAbandonedUploads :many
SELECT *
FROM uploads
WHERE status = 'IN_PROGRESS'
  AND updated_at <= sqlc.arg(updated_before)
ORDER BY updated_at ASC, id ASC
LIMIT sqlc.arg(row_limit);

-- name: ListUploadStorageKeys :many
SELECT storage_key
FROM uploads
WHERE status <> 'ABORTED'
ORDER BY storage_key ASC;
