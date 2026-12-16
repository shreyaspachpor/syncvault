-- name: LockExpiredChunks :many
-- Unreferenced chunks past the grace period, row-locked so a concurrent commit waits for the sweep.
SELECT namespace_id, hash, storage_key
FROM chunks
WHERE ref_count = 0 AND last_referenced_at < sqlc.arg(cutoff)
ORDER BY last_referenced_at
LIMIT sqlc.arg(batch)
FOR UPDATE SKIP LOCKED;

-- name: DeleteChunks :one
-- Deletes the rows (still unreferenced) and gives their stored bytes back to the namespace owners' used_bytes.
WITH gone AS (
    DELETE FROM chunks c
    USING (SELECT unnest(sqlc.arg(namespaces)::uuid[]) AS namespace_id, unnest(sqlc.arg(hashes)::text[]) AS hash) d
    WHERE c.namespace_id = d.namespace_id AND c.hash = d.hash AND c.ref_count = 0
    RETURNING c.namespace_id, c.stored_size
), per_owner AS (
    SELECT n.owner_id, sum(g.stored_size) AS bytes
    FROM gone g JOIN namespaces n ON n.id = g.namespace_id
    GROUP BY n.owner_id
), credit AS (
    UPDATE users u SET used_bytes = greatest(u.used_bytes - p.bytes, 0)
    FROM per_owner p WHERE u.id = p.owner_id
)
SELECT count(*)::bigint AS deleted, COALESCE(sum(stored_size), 0)::bigint AS bytes FROM gone;

-- name: ChunkRefDrift :many
-- Chunks whose ref_count differs from the number of version_chunks rows that name them in their namespace.
WITH actual AS (
    SELECT f.namespace_id, vc.chunk_hash AS hash, count(*) AS n
    FROM version_chunks vc
    JOIN file_versions fv ON fv.id = vc.version_id
    JOIN files f ON f.id = fv.file_id
    GROUP BY f.namespace_id, vc.chunk_hash
)
SELECT c.namespace_id, c.hash, c.ref_count, COALESCE(a.n, 0)::bigint AS actual
FROM chunks c
LEFT JOIN actual a ON a.namespace_id = c.namespace_id AND a.hash = c.hash
WHERE c.ref_count <> COALESCE(a.n, 0)
LIMIT sqlc.arg(batch);

-- name: LockChunks :exec
-- Waits for in-flight commits that touch these chunks; the repair that follows is a new statement, so it sees them.
SELECT 1 FROM chunks c
JOIN (SELECT unnest(sqlc.arg(namespaces)::uuid[]) AS namespace_id, unnest(sqlc.arg(hashes)::text[]) AS hash) k
  ON k.namespace_id = c.namespace_id AND k.hash = c.hash
ORDER BY c.namespace_id, c.hash
FOR UPDATE OF c;

-- name: RepairChunkRefs :one
-- Recounts the given chunks under the locks and fixes the ones still wrong; returns how many it changed.
-- A chunk that ends up unreferenced starts its grace period now.
WITH k AS (
    SELECT unnest(sqlc.arg(namespaces)::uuid[]) AS namespace_id, unnest(sqlc.arg(hashes)::text[]) AS hash
), actual AS (
    SELECT k.namespace_id, k.hash,
           (SELECT count(*) FROM version_chunks vc
              JOIN file_versions fv ON fv.id = vc.version_id
              JOIN files f ON f.id = fv.file_id
             WHERE vc.chunk_hash = k.hash AND f.namespace_id = k.namespace_id) AS n
    FROM k
), fixed AS (
    UPDATE chunks c
    SET ref_count = a.n,
        last_referenced_at = CASE WHEN a.n = 0 THEN now() ELSE c.last_referenced_at END
    FROM actual a
    WHERE c.namespace_id = a.namespace_id AND c.hash = a.hash AND c.ref_count <> a.n
    RETURNING 1
)
SELECT count(*)::bigint FROM fixed;

-- name: MissingChunkRows :one
-- References to chunks that have no row (a data-loss signal; the sweep reports it but cannot repair it).
SELECT count(*)::bigint FROM (
    SELECT DISTINCT f.namespace_id, vc.chunk_hash
    FROM version_chunks vc
    JOIN file_versions fv ON fv.id = vc.version_id
    JOIN files f ON f.id = fv.file_id
    WHERE NOT EXISTS (SELECT 1 FROM chunks c WHERE c.namespace_id = f.namespace_id AND c.hash = vc.chunk_hash)
) m;

-- name: StoredChunkKeys :many
-- Of the given (namespace, hash) pairs, the ones that have a chunks row.
SELECT c.namespace_id, c.hash
FROM chunks c
JOIN (SELECT unnest(sqlc.arg(namespaces)::uuid[]) AS namespace_id, unnest(sqlc.arg(hashes)::text[]) AS hash) k
  ON k.namespace_id = c.namespace_id AND k.hash = c.hash;

-- name: ScrubBatch :many
-- The next live chunks after the cursor in primary-key order (no sort, no random()). Encrypted namespaces are
-- skipped: their hashes are keyed (CP11).
SELECT c.namespace_id, c.hash, c.storage_key, c.size, c.encoding
FROM chunks c JOIN namespaces n ON n.id = c.namespace_id
WHERE (c.namespace_id, c.hash) > (sqlc.arg(after_namespace)::uuid, sqlc.arg(after_hash)::text)
  AND c.ref_count > 0 AND NOT n.encrypted
ORDER BY c.namespace_id, c.hash
LIMIT sqlc.arg(sample);

-- name: GetGCCursor :one
SELECT COALESCE((SELECT position FROM gc_cursors WHERE name = sqlc.arg(name)), '')::text;

-- name: SetGCCursor :exec
INSERT INTO gc_cursors (name, position) VALUES (sqlc.arg(name), sqlc.arg(position))
ON CONFLICT (name) DO UPDATE SET position = EXCLUDED.position, updated_at = now();

-- name: ChunkStats :one
SELECT count(*)::bigint AS chunks,
       COALESCE(sum(size), 0)::bigint AS unique_bytes,
       COALESCE(sum(stored_size), 0)::bigint AS stored_bytes,
       COALESCE(sum(size * ref_count), 0)::bigint AS referenced_bytes
FROM chunks;
