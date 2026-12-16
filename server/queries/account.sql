-- Account (CP8): usage, profile, deletion.

-- name: GetUsage :one
-- logical: current sizes of live files in namespaces the user owns; unique: plaintext bytes of their chunks.
SELECT u.used_bytes, u.quota_bytes,
       COALESCE((SELECT sum(f.size) FROM files f JOIN namespaces n ON n.id = f.namespace_id
                 WHERE n.owner_id = u.id AND f.deleted_at IS NULL AND NOT f.is_dir), 0)::bigint AS logical_bytes,
       COALESCE((SELECT sum(c.size) FROM chunks c JOIN namespaces n ON n.id = c.namespace_id
                 WHERE n.owner_id = u.id), 0)::bigint AS unique_bytes
FROM users u WHERE u.id = $1;

-- name: SetDisplayName :exec
UPDATE users SET display_name = sqlc.arg(display_name) WHERE id = sqlc.arg(id);

-- name: GetPasswordHash :one
SELECT password_hash FROM users WHERE id = $1;

-- name: ForeignMountsOf :many
-- Mount rows in other users' roots that point at namespaces the user owns, in lock order.
SELECT f.namespace_id, f.id FROM files f JOIN namespaces n ON n.id = f.mount_namespace_id
WHERE n.owner_id = sqlc.arg(user_id) AND f.namespace_id NOT IN (SELECT id FROM namespaces WHERE owner_id = sqlc.arg(user_id))
ORDER BY f.namespace_id;

-- name: ListUserDevices :many
SELECT id FROM devices WHERE user_id = $1 AND revoked_at IS NULL;

-- name: ClearRootNamespace :exec
UPDATE users SET root_namespace_id = NULL WHERE id = $1;

-- name: DeleteUserNamespaces :exec
-- Cascades to the namespaces' files, chunks rows, change log, members, and other users' mounts of them.
DELETE FROM namespaces WHERE owner_id = $1;

-- name: DeleteUser :exec
DELETE FROM users WHERE id = $1;

-- name: GetQuota :one
-- The used and quota bytes of the namespace's owner.
SELECT u.used_bytes, u.quota_bytes FROM users u JOIN namespaces n ON n.owner_id = u.id WHERE n.id = $1;

-- name: MembersOfOwnedShares :many
-- Other users who belong to a namespace the user owns: they lose it when the account is deleted.
SELECT DISTINCT m.user_id FROM namespace_members m JOIN namespaces n ON n.id = m.namespace_id
WHERE n.owner_id = sqlc.arg(user_id) AND m.user_id <> sqlc.arg(user_id);
