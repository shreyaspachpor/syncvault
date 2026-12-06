-- name: CreateDevice :one
INSERT INTO devices (user_id, name, platform, client_version)
VALUES (sqlc.arg(user_id), sqlc.arg(name), sqlc.arg(platform), sqlc.arg(client_version))
RETURNING *;

-- name: GetActiveDevice :one
SELECT * FROM devices WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND revoked_at IS NULL;

-- CheckDevice runs on every authenticated request; last_seen_at is written at most once a minute.
-- name: CheckDevice :one
WITH touched AS (
    UPDATE devices SET last_seen_at = now()
    WHERE devices.id = sqlc.arg(id) AND devices.user_id = sqlc.arg(user_id) AND devices.revoked_at IS NULL
      AND devices.last_seen_at < now() - interval '1 minute'
    RETURNING devices.id
)
SELECT EXISTS (
    SELECT 1 FROM devices d WHERE d.id = sqlc.arg(id) AND d.user_id = sqlc.arg(user_id) AND d.revoked_at IS NULL
);

-- name: ListDevices :many
SELECT * FROM devices WHERE user_id = $1 AND revoked_at IS NULL ORDER BY created_at;

-- name: RenameDevice :one
UPDATE devices SET name = sqlc.arg(name)
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND revoked_at IS NULL
RETURNING *;

-- name: RevokeDevice :execrows
UPDATE devices SET revoked_at = now()
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND revoked_at IS NULL;
