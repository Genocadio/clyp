-- name: CreateServerDeliveryReservation :exec
INSERT INTO delivery_reservations (
    id,
    share_id,
    item_id,
    transfer_id,
    route,
    capability_id,
    status,
    created_at,
    expires_at,
    completed_at,
    released_at
) VALUES ($1, $2, $3, NULL, 'server', $4, $5, $6, $7, $8, $9);

-- name: CreateDirectDeliveryReservation :exec
INSERT INTO delivery_reservations (
    id,
    share_id,
    item_id,
    transfer_id,
    route,
    capability_id,
    status,
    created_at,
    expires_at,
    completed_at,
    released_at
) VALUES ($1, $2, NULL, $3, 'direct', $4, $5, $6, $7, $8, $9);

-- name: CreateFallbackDeliveryReservation :exec
INSERT INTO delivery_reservations (
    id,
    share_id,
    item_id,
    transfer_id,
    route,
    capability_id,
    status,
    created_at,
    expires_at,
    completed_at,
    released_at
) VALUES ($1, $2, NULL, $3, 'server', $4, $5, $6, $7, $8, $9);

-- name: GetDeliveryReservation :one
SELECT id, share_id, COALESCE(item_id, '') AS item_id,
       COALESCE(transfer_id, '') AS transfer_id, route, capability_id,
       status, created_at, expires_at, completed_at, released_at
FROM delivery_reservations
WHERE id = $1;

-- name: GetDeliveryReservationByTransfer :one
SELECT id, share_id, COALESCE(item_id, '') AS item_id,
       COALESCE(transfer_id, '') AS transfer_id, route, capability_id,
       status, created_at, expires_at, completed_at, released_at
FROM delivery_reservations
WHERE COALESCE(transfer_id, '') = sqlc.arg(transfer_id);

-- name: CountActiveDeliveryReservations :one
SELECT COUNT(*)
FROM delivery_reservations
WHERE share_id = sqlc.arg(share_id)
  AND status = 'ACTIVE'
  AND expires_at > sqlc.arg(now);

-- name: CompleteDeliveryReservation :execrows
UPDATE delivery_reservations
SET status = 'COMPLETED',
    completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id)
  AND status = 'ACTIVE';

-- name: ReleaseDeliveryReservation :execrows
UPDATE delivery_reservations
SET status = 'RELEASED',
    released_at = sqlc.arg(released_at)
WHERE id = sqlc.arg(id)
  AND status = 'ACTIVE';

-- name: ExpireDeliveryReservation :execrows
UPDATE delivery_reservations
SET status = 'EXPIRED'
WHERE id = sqlc.arg(id)
  AND status = 'ACTIVE';

-- name: SetDeliveryReservationServerRoute :execrows
UPDATE delivery_reservations
SET route = 'server'
WHERE id = sqlc.arg(id)
  AND route = 'direct'
  AND status = 'ACTIVE';

-- name: DeleteDeliveryReservationsByShare :exec
DELETE FROM delivery_reservations
WHERE share_id = $1;

-- name: ListExpiredDeliveryReservations :many
SELECT id, share_id, COALESCE(item_id, '') AS item_id,
       COALESCE(transfer_id, '') AS transfer_id, route, capability_id,
       status, created_at, expires_at, completed_at, released_at
FROM delivery_reservations
WHERE status = 'ACTIVE'
  AND expires_at <= sqlc.arg(expires_at)
ORDER BY expires_at ASC
LIMIT sqlc.arg(row_limit);
