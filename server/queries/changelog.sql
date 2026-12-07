-- Change log, cursors and Merkle tree input (CP5).

-- name: AppendChanges :one
-- One row per file id, in order; returns the highest seq written (0 when file_ids is empty).
-- Callers hold the namespace tree lock (see migration 00003).
WITH ins AS (
    INSERT INTO change_log (namespace_id, file_id, action, version_no, actor_device_id)
    SELECT sqlc.arg(namespace_id)::uuid, f.id, sqlc.arg(action)::text, sqlc.arg(version_no)::bigint, sqlc.narg(actor_device_id)::uuid
    FROM unnest(sqlc.arg(file_ids)::uuid[]) WITH ORDINALITY AS f(id, ord)
    ORDER BY f.ord
    RETURNING seq
)
SELECT COALESCE(max(seq), 0)::bigint FROM ins;

-- name: ListChanges :many
SELECT seq, file_id, action, version_no, actor_device_id, at FROM change_log
WHERE namespace_id = sqlc.arg(namespace_id) AND seq > sqlc.arg(since_seq)
ORDER BY seq
LIMIT sqlc.arg(row_limit);

-- name: FileInfosByIDs :many
-- Current state, including items in the trash.
SELECT * FROM file_info WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ChangeLogFloor :one
SELECT COALESCE((SELECT fl.deleted_through FROM change_log_floor fl WHERE fl.namespace_id = sqlc.arg(namespace_id)::uuid), 0)::bigint;

-- name: CurrentSeq :one
-- The namespace's latest seq, also after compaction removed every row.
SELECT GREATEST(
    COALESCE((SELECT max(cl.seq) FROM change_log cl WHERE cl.namespace_id = sqlc.arg(namespace_id)::uuid), 0),
    COALESCE((SELECT fl.deleted_through FROM change_log_floor fl WHERE fl.namespace_id = sqlc.arg(namespace_id)::uuid), 0)
)::bigint;

-- name: UpsertDeviceCursor :exec
INSERT INTO device_cursors (device_id, namespace_id, last_seq) VALUES ($1, $2, $3)
ON CONFLICT (device_id, namespace_id) DO UPDATE SET last_seq = EXCLUDED.last_seq, updated_at = now();

-- name: CompactChangeLog :execrows
-- Deletes rows older than the cutoff and remembers the highest removed seq per namespace.
WITH del AS (
    DELETE FROM change_log WHERE at < sqlc.arg(cutoff)::timestamptz RETURNING namespace_id, seq
), floors AS (
    INSERT INTO change_log_floor (namespace_id, deleted_through)
    SELECT namespace_id, max(seq) FROM del GROUP BY namespace_id
    ON CONFLICT (namespace_id) DO UPDATE SET deleted_through = GREATEST(change_log_floor.deleted_through, EXCLUDED.deleted_through)
)
SELECT 1 FROM del;

-- name: MemberNamespaces :many
SELECT namespace_id FROM namespace_members WHERE user_id = $1;

-- name: LiveTree :many
-- Every live item of a namespace: the input to its Merkle folder hashes.
SELECT id, parent_id, name, is_dir, content_hash FROM file_info WHERE namespace_id = $1 AND deleted_at IS NULL;
