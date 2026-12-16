-- name: ExistingChunks :many
-- Also restarts the GC grace period of unreferenced chunks it reports as present, so one that is about to be
-- reused is not swept before the upload that relies on it commits.
WITH touched AS (
    UPDATE chunks u SET last_referenced_at = now()
    WHERE u.namespace_id = sqlc.arg(namespace_id) AND u.hash = ANY (sqlc.arg(hashes)::text[]) AND u.ref_count = 0
    RETURNING 1
)
SELECT c.hash FROM chunks c WHERE c.namespace_id = sqlc.arg(namespace_id) AND c.hash = ANY (sqlc.arg(hashes)::text[]);

-- name: CreateUploadSession :one
INSERT INTO upload_sessions (namespace_id, user_id, device_id, file_id, parent_id, name, base_version, size, chunk_list, key_epoch, expires_at)
VALUES (sqlc.arg(namespace_id), sqlc.arg(user_id), sqlc.arg(device_id), sqlc.narg(file_id), sqlc.narg(parent_id),
        sqlc.arg(name), sqlc.arg(base_version), sqlc.arg(size), sqlc.arg(chunk_list), sqlc.arg(key_epoch), now() + interval '24 hours')
RETURNING id, expires_at;

-- name: GetUploadSession :one
SELECT * FROM upload_sessions WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: LockUploadSession :one
SELECT * FROM upload_sessions WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) FOR UPDATE;

-- name: FinishUploadSession :exec
UPDATE upload_sessions SET status = sqlc.arg(status), result = sqlc.narg(result) WHERE id = sqlc.arg(id);

-- name: GetDeviceName :one
SELECT name FROM devices WHERE id = $1;

-- name: InsertVersion :one
INSERT INTO file_versions (file_id, version_no, size, content_hash, created_by_user, created_by_device, origin)
VALUES (sqlc.arg(file_id), sqlc.arg(version_no), sqlc.arg(size), sqlc.arg(content_hash),
        sqlc.arg(created_by_user), sqlc.arg(created_by_device), sqlc.arg(origin))
RETURNING id;

-- name: InsertVersionChunks :exec
INSERT INTO version_chunks (version_id, idx, chunk_hash, "offset", length)
SELECT sqlc.arg(version_id)::uuid, unnest(sqlc.arg(idxs)::int[]), unnest(sqlc.arg(hashes)::text[]),
       unnest(sqlc.arg(offsets)::bigint[]), unnest(sqlc.arg(lengths)::bigint[]);

-- name: SetCurrentVersion :exec
UPDATE files SET current_version = sqlc.arg(version_no), size = sqlc.arg(size) WHERE id = sqlc.arg(id);

-- name: LockRecordedChunks :one
-- Row-locks the namespace's chunks for these hashes until the commit ends, so the GC sweep (SKIP LOCKED) cannot
-- delete one between the commit's check and its new reference; returns how many still exist.
SELECT count(*)::bigint FROM (
    SELECT 1 FROM chunks
    WHERE namespace_id = sqlc.arg(namespace_id) AND hash = ANY (sqlc.arg(hashes)::text[])
    ORDER BY hash
    FOR UPDATE
) l;

-- name: AddChunkRefs :one
-- Adds n references per hash; returns the stored bytes of chunks that are new to the namespace.
WITH input AS (
    SELECT unnest(sqlc.arg(hashes)::text[]) AS hash, unnest(sqlc.arg(sizes)::bigint[]) AS size,
           unnest(sqlc.arg(stored_sizes)::bigint[]) AS stored_size, unnest(sqlc.arg(encodings)::text[]) AS encoding,
           unnest(sqlc.arg(refs)::bigint[]) AS n
), up AS (
    INSERT INTO chunks AS c (namespace_id, hash, size, stored_size, encoding, storage_key, ref_count)
    SELECT sqlc.arg(namespace_id)::uuid, i.hash, i.size, i.stored_size, i.encoding,
           sqlc.arg(namespace_id)::uuid::text || '/' || left(i.hash, 2) || '/' || i.hash, i.n
    FROM input i
    ON CONFLICT (namespace_id, hash) DO UPDATE
        SET ref_count = c.ref_count + EXCLUDED.ref_count, last_referenced_at = now()
    RETURNING (xmax = 0) AS inserted, c.stored_size
)
SELECT COALESCE(sum(up.stored_size) FILTER (WHERE up.inserted), 0)::bigint FROM up;

-- name: AddUsedBytes :one
-- Charges the namespace's owner; over is true when the new total exceeds their quota.
UPDATE users SET used_bytes = used_bytes + sqlc.arg(bytes)
WHERE users.id = (SELECT n.owner_id FROM namespaces n WHERE n.id = sqlc.arg(namespace_id))
RETURNING (used_bytes > quota_bytes)::boolean AS over;
