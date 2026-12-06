-- Versions, trash and retention (CP4).
-- Chunk ref_counts move in the same statement as the rows that reference them. Objects are deleted later by
-- chunk GC (CP9) once ref_count has been 0 for 24 h, so a drop to 0 stamps last_referenced_at.

-- name: GetFileInfoAny :one
-- Like GetFileInfo, but also finds items in the trash.
SELECT * FROM file_info WHERE id = $1;

-- name: ListVersions :many
SELECT v.version_no, v.size, v.content_hash, v.origin, COALESCE(d.name, '')::text AS device_name, v.created_at
FROM file_versions v
LEFT JOIN devices d ON d.id = v.created_by_device
WHERE v.file_id = $1
ORDER BY v.version_no DESC;

-- name: GetVersion :one
SELECT id, size, content_hash FROM file_versions WHERE file_id = sqlc.arg(file_id) AND version_no = sqlc.arg(version_no);

-- name: CopyVersionChunks :exec
INSERT INTO version_chunks (version_id, idx, chunk_hash, "offset", length)
SELECT sqlc.arg(new_version_id)::uuid, idx, chunk_hash, "offset", length
FROM version_chunks WHERE version_id = sqlc.arg(old_version_id)::uuid;

-- name: AddVersionRefs :exec
-- One more reference for every chunk row of the version (restore: no bytes move).
UPDATE chunks c SET ref_count = c.ref_count + r.n, last_referenced_at = now()
FROM (SELECT chunk_hash, count(*) AS n FROM version_chunks WHERE version_id = sqlc.arg(version_id) GROUP BY chunk_hash) r
WHERE c.namespace_id = sqlc.arg(namespace_id) AND c.hash = r.chunk_hash;

-- name: ListTrash :many
-- Top-level deleted items: their parent is live, gone, or was deleted at a different time.
SELECT sqlc.embed(fi) FROM file_info fi
LEFT JOIN files p ON p.id = fi.parent_id
WHERE fi.namespace_id = $1 AND fi.deleted_at IS NOT NULL
  AND (p.id IS NULL OR p.deleted_at IS DISTINCT FROM fi.deleted_at)
ORDER BY fi.deleted_at DESC, lower(fi.name);

-- name: NameInUse :one
SELECT EXISTS (
    SELECT 1 FROM files
    WHERE namespace_id = sqlc.arg(namespace_id)
      AND COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg(parent_id)::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
      AND lower(name) = lower(sqlc.arg(name)) AND deleted_at IS NULL
);

-- name: RestoreItem :exec
UPDATE files SET deleted_at = NULL, parent_id = sqlc.narg(parent_id), name = sqlc.arg(name) WHERE id = sqlc.arg(id);

-- name: RestoreDescendants :many
-- Brings back what was deleted together with the item (same deleted_at); older deletions stay in the trash.
WITH RECURSIVE sub AS (
    SELECT f.id FROM files f WHERE f.parent_id = sqlc.arg(id) AND f.deleted_at = sqlc.arg(deleted_at)
    UNION ALL
    SELECT f.id FROM files f JOIN sub ON f.parent_id = sub.id WHERE f.deleted_at = sqlc.arg(deleted_at)
)
UPDATE files SET deleted_at = NULL WHERE id IN (SELECT id FROM sub) RETURNING id;

-- name: PurgeSubtree :many
-- Permanently removes a trashed item and the trashed items under it, releasing the chunk references of every
-- version. It walks only through deleted rows: a live row under a deleted folder (which the namespace lock
-- prevents) makes the parent's foreign key fail the statement instead of losing that file.
WITH RECURSIVE sub AS (
    SELECT f.id FROM files f WHERE f.id = $1 AND f.deleted_at IS NOT NULL
    UNION ALL
    SELECT f.id FROM files f JOIN sub ON f.parent_id = sub.id WHERE f.deleted_at IS NOT NULL
), refs AS (
    SELECT f.namespace_id, vc.chunk_hash AS hash, count(*) AS n
    FROM sub
    JOIN files f ON f.id = sub.id
    JOIN file_versions fv ON fv.file_id = f.id
    JOIN version_chunks vc ON vc.version_id = fv.id
    GROUP BY f.namespace_id, vc.chunk_hash
), dec AS (
    UPDATE chunks c SET ref_count = c.ref_count - refs.n, last_referenced_at = now()
    FROM refs WHERE c.namespace_id = refs.namespace_id AND c.hash = refs.hash
)
DELETE FROM files WHERE id IN (SELECT id FROM sub) RETURNING id;

-- name: TrashNamespacesBefore :many
-- Namespaces with trash older than the cutoff, in lock order.
SELECT DISTINCT namespace_id FROM files WHERE deleted_at < sqlc.arg(cutoff)::timestamptz ORDER BY namespace_id;

-- name: PurgeTrashBefore :many
-- Trash older than the cutoff. A descendant is never deleted later than its ancestor, so whole subtrees go.
-- Deleted ancestors of a live file (only possible through a race before CP4) are kept, so nothing live is lost
-- and the job never wedges on the foreign key.
WITH RECURSIVE kept AS (
    SELECT p.id, p.parent_id FROM files c JOIN files p ON p.id = c.parent_id
    WHERE c.deleted_at IS NULL AND p.deleted_at IS NOT NULL
    UNION
    SELECT g.id, g.parent_id FROM files g JOIN kept k ON g.id = k.parent_id
), doomed AS (
    SELECT f.id, f.namespace_id FROM files f
    WHERE f.deleted_at < sqlc.arg(cutoff)::timestamptz AND f.id NOT IN (SELECT k.id FROM kept k)
), refs AS (
    SELECT d.namespace_id, vc.chunk_hash AS hash, count(*) AS n
    FROM doomed d
    JOIN file_versions fv ON fv.file_id = d.id
    JOIN version_chunks vc ON vc.version_id = fv.id
    GROUP BY d.namespace_id, vc.chunk_hash
), dec AS (
    UPDATE chunks c SET ref_count = c.ref_count - refs.n, last_referenced_at = now()
    FROM refs WHERE c.namespace_id = refs.namespace_id AND c.hash = refs.hash
)
DELETE FROM files WHERE id IN (SELECT id FROM doomed) RETURNING namespace_id, id;

-- name: PruneVersions :execrows
-- Spec retention: every version for 30 days, then the newest 50 per file. The current version is always kept.
-- shortcut: ranks every version in one pass; batch by file or add a created_at index when the table is large (CP9).
WITH ranked AS (
    SELECT fv.id, fv.version_no, fv.created_at, f.namespace_id, f.current_version,
           row_number() OVER (PARTITION BY fv.file_id ORDER BY fv.version_no DESC) AS rn
    FROM file_versions fv JOIN files f ON f.id = fv.file_id
), doomed AS (
    SELECT r.id, r.namespace_id FROM ranked r
    WHERE r.rn > 50 AND r.created_at < sqlc.arg(cutoff)::timestamptz AND r.version_no <> r.current_version
), refs AS (
    SELECT d.namespace_id, vc.chunk_hash AS hash, count(*) AS n
    FROM doomed d JOIN version_chunks vc ON vc.version_id = d.id
    GROUP BY d.namespace_id, vc.chunk_hash
), dec AS (
    UPDATE chunks c SET ref_count = c.ref_count - refs.n, last_referenced_at = now()
    FROM refs WHERE c.namespace_id = refs.namespace_id AND c.hash = refs.hash
)
DELETE FROM file_versions WHERE id IN (SELECT id FROM doomed);

-- name: TryRetentionLock :one
-- Only one server instance runs the retention job at a time; released at commit.
SELECT pg_try_advisory_xact_lock(hashtextextended('syncvault:retention', 0));
