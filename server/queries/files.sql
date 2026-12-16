-- name: GetMembership :one
SELECT m.role, n.owner_id FROM namespace_members m
JOIN namespaces n ON n.id = m.namespace_id
WHERE m.namespace_id = sqlc.arg(namespace_id) AND m.user_id = sqlc.arg(user_id);

-- name: GetRootNamespace :one
SELECT root_namespace_id FROM users WHERE id = $1;

-- name: GetFileInfo :one
SELECT * FROM file_info WHERE id = $1 AND deleted_at IS NULL;

-- name: ListFolder :many
SELECT * FROM file_info
WHERE namespace_id = sqlc.arg(namespace_id)
  AND COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg(parent_id)::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND deleted_at IS NULL
ORDER BY is_dir DESC, lower(name);

-- name: Breadcrumbs :many
-- The folder and its ancestors, root first.
WITH RECURSIVE up AS (
    SELECT f.id, f.parent_id, 0 AS depth FROM files f WHERE f.id = $1
    UNION ALL
    SELECT f.id, f.parent_id, up.depth + 1 FROM files f JOIN up ON f.id = up.parent_id
)
SELECT sqlc.embed(fi) FROM up JOIN file_info fi ON fi.id = up.id ORDER BY up.depth DESC;

-- name: InsertFile :one
-- Returns no row when the name is taken in that folder.
INSERT INTO files (namespace_id, parent_id, name, is_dir)
VALUES (sqlc.arg(namespace_id), sqlc.narg(parent_id), sqlc.arg(name), sqlc.arg(is_dir))
ON CONFLICT (namespace_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name))
    WHERE deleted_at IS NULL DO NOTHING
RETURNING id;

-- name: LockFile :one
SELECT id, namespace_id, parent_id, name, is_dir, current_version, deleted_at FROM files WHERE id = $1 FOR UPDATE;

-- name: LockNamespaceTree :exec
-- Serialises moves in a namespace so two concurrent folder moves cannot form a cycle.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(namespace_id)::uuid::text, 0));

-- name: IsInSubtree :one
-- True when candidate is folder or one of its descendants (walks up from candidate).
WITH RECURSIVE up AS (
    SELECT f.id, f.parent_id FROM files f WHERE f.id = sqlc.arg(candidate)
    UNION ALL
    SELECT f.id, f.parent_id FROM files f JOIN up ON f.id = up.parent_id
)
SELECT (count(*) > 0)::boolean AS found FROM up u WHERE u.id = sqlc.arg(folder)::uuid;

-- name: MoveFile :exec
UPDATE files SET parent_id = sqlc.narg(parent_id), name = sqlc.arg(name) WHERE id = sqlc.arg(id);

-- name: SoftDeleteSubtree :many
-- now() is the transaction time, so the whole subtree gets one deleted_at.
WITH RECURSIVE sub AS (
    SELECT f.id FROM files f WHERE f.id = $1 AND f.deleted_at IS NULL
    UNION ALL
    SELECT f.id FROM files f JOIN sub ON f.parent_id = sub.id WHERE f.deleted_at IS NULL
)
UPDATE files SET deleted_at = now() WHERE id IN (SELECT id FROM sub) RETURNING id;

-- name: GetVersionChunks :many
SELECT vc.chunk_hash, vc."offset", vc.length, c.encoding, c.storage_key
FROM file_versions v
JOIN version_chunks vc ON vc.version_id = v.id
JOIN chunks c ON c.namespace_id = sqlc.arg(namespace_id) AND c.hash = vc.chunk_hash
WHERE v.file_id = sqlc.arg(file_id) AND v.version_no = sqlc.arg(version_no)
ORDER BY vc.idx;

-- name: VersionExists :one
SELECT EXISTS (SELECT 1 FROM file_versions WHERE file_id = sqlc.arg(file_id) AND version_no = sqlc.arg(version_no));

-- name: GetIdempotent :one
SELECT procedure, response FROM idempotency_keys
WHERE user_id = sqlc.arg(user_id) AND key = sqlc.arg(key) AND created_at > now() - interval '24 hours';

-- name: PutIdempotent :exec
-- An expired row with the same key is replaced; a live one is kept (the first result wins).
INSERT INTO idempotency_keys (user_id, key, procedure, response)
VALUES (sqlc.arg(user_id), sqlc.arg(key), sqlc.arg(procedure), sqlc.arg(response))
ON CONFLICT (user_id, key) DO UPDATE
    SET procedure = EXCLUDED.procedure, response = EXCLUDED.response, created_at = now()
    WHERE idempotency_keys.created_at <= now() - interval '24 hours';

-- name: PurgeIdempotent :exec
DELETE FROM idempotency_keys WHERE user_id = $1 AND created_at <= now() - interval '24 hours';

-- name: LiveSubtree :many
-- The item and its live descendants, parents before children (cross-namespace moves).
WITH RECURSIVE sub AS (
    SELECT f.id, f.parent_id, f.name, f.is_dir, f.current_version, f.size, f.mount_namespace_id, 0 AS depth
    FROM files f WHERE f.id = $1 AND f.deleted_at IS NULL
    UNION ALL
    SELECT f.id, f.parent_id, f.name, f.is_dir, f.current_version, f.size, f.mount_namespace_id, sub.depth + 1
    FROM files f JOIN sub ON f.parent_id = sub.id WHERE f.deleted_at IS NULL
)
SELECT id, parent_id, name, is_dir, current_version, size, (mount_namespace_id IS NOT NULL)::boolean AS is_mount
FROM sub ORDER BY depth, id;

-- name: CurrentChunksOf :many
-- The chunks of the current versions of the given files, with how often each is referenced.
SELECT c.hash, c.size, c.stored_size, c.encoding, c.storage_key, count(*)::bigint AS n
FROM files f
JOIN file_versions fv ON fv.file_id = f.id AND fv.version_no = f.current_version
JOIN version_chunks vc ON vc.version_id = fv.id
JOIN chunks c ON c.namespace_id = f.namespace_id AND c.hash = vc.chunk_hash
WHERE f.id = ANY(sqlc.arg(ids)::uuid[])
GROUP BY c.hash, c.size, c.stored_size, c.encoding, c.storage_key
ORDER BY c.hash;

