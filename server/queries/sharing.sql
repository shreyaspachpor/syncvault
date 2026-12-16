-- Sharing (CP8). Converting a folder moves its subtree into a new shared namespace in one transaction; the
-- chunk objects were copied to the new namespace's keys beforehand (ADR 0008).

-- name: GetNamespace :one
SELECT n.kind, n.owner_id, n.encrypted, u.display_name AS owner_display_name
FROM namespaces n JOIN users u ON u.id = n.owner_id WHERE n.id = $1;

-- name: CreateSharedNamespace :exec
INSERT INTO namespaces (id, kind, owner_id) VALUES (sqlc.arg(id), 'shared', sqlc.arg(owner_id));

-- name: SubtreeHasMount :one
-- True when the folder or anything under it (trash included) is a mount.
WITH RECURSIVE sub AS (
    SELECT f.id, f.mount_namespace_id FROM files f WHERE f.id = $1
    UNION ALL
    SELECT f.id, f.mount_namespace_id FROM files f JOIN sub ON f.parent_id = sub.id
)
SELECT EXISTS (SELECT 1 FROM sub WHERE mount_namespace_id IS NOT NULL);

-- name: SubtreeChunks :many
-- Every chunk referenced by any version of anything under the folder (trash included), with its reference count.
WITH RECURSIVE sub AS (
    SELECT f.id FROM files f WHERE f.parent_id = sqlc.arg(folder)
    UNION ALL
    SELECT f.id FROM files f JOIN sub ON f.parent_id = sub.id
), refs AS (
    SELECT vc.chunk_hash AS hash, count(*)::bigint AS n
    FROM sub JOIN file_versions fv ON fv.file_id = sub.id JOIN version_chunks vc ON vc.version_id = fv.id
    GROUP BY vc.chunk_hash
)
SELECT c.hash, c.size, c.stored_size, c.encoding, c.storage_key, refs.n
FROM refs JOIN chunks c ON c.namespace_id = sqlc.arg(namespace_id) AND c.hash = refs.hash
ORDER BY c.hash;

-- name: InsertMovedChunks :one
-- Records the copied chunks in the new namespace; returns their stored bytes for the owner's used_bytes.
WITH input AS (
    SELECT unnest(sqlc.arg(hashes)::text[]) AS hash, unnest(sqlc.arg(sizes)::bigint[]) AS size,
           unnest(sqlc.arg(stored_sizes)::bigint[]) AS stored_size, unnest(sqlc.arg(encodings)::text[]) AS encoding,
           unnest(sqlc.arg(refs)::bigint[]) AS n
), ins AS (
    INSERT INTO chunks (namespace_id, hash, size, stored_size, encoding, storage_key, ref_count)
    SELECT sqlc.arg(namespace_id)::uuid, i.hash, i.size, i.stored_size, i.encoding,
           sqlc.arg(namespace_id)::uuid::text || '/' || left(i.hash, 2) || '/' || i.hash, i.n
    FROM input i
    RETURNING stored_size
)
SELECT COALESCE(sum(stored_size), 0)::bigint FROM ins;

-- name: ReleaseChunkRefs :exec
-- The source namespace loses the moved references; chunks that reach 0 wait for GC (CP9) like any other.
UPDATE chunks c SET ref_count = c.ref_count - r.n, last_referenced_at = now()
FROM (SELECT unnest(sqlc.arg(hashes)::text[]) AS hash, unnest(sqlc.arg(refs)::bigint[]) AS n) r
WHERE c.namespace_id = sqlc.arg(namespace_id) AND c.hash = r.hash;

-- name: MoveSubtreeToNamespace :many
-- Moves everything under the folder into namespace_id; the folder's children become the new namespace's top level.
WITH RECURSIVE sub AS (
    SELECT f.id FROM files f WHERE f.parent_id = sqlc.arg(folder)
    UNION ALL
    SELECT f.id FROM files f JOIN sub ON f.parent_id = sub.id
)
UPDATE files f SET namespace_id = sqlc.arg(namespace_id),
    parent_id = CASE WHEN f.parent_id = sqlc.arg(folder) THEN NULL ELSE f.parent_id END
WHERE f.id IN (SELECT id FROM sub)
RETURNING f.id, (f.deleted_at IS NULL)::boolean AS live;

-- name: SetMount :exec
UPDATE files SET mount_namespace_id = sqlc.arg(namespace_id) WHERE id = sqlc.arg(id);

-- name: InsertMount :one
-- Returns no row when the name is taken at the top of the member's root.
INSERT INTO files (namespace_id, parent_id, name, is_dir, mount_namespace_id)
VALUES (sqlc.arg(namespace_id), NULL, sqlc.arg(name), true, sqlc.arg(mount_namespace_id))
ON CONFLICT (namespace_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name))
    WHERE deleted_at IS NULL DO NOTHING
RETURNING id;

-- name: UpsertMember :one
-- Adds a member, or changes an existing non-owner member's role. inserted is false for an existing member.
INSERT INTO namespace_members (namespace_id, user_id, role, mount_parent_id, mount_name)
VALUES (sqlc.arg(namespace_id), sqlc.arg(user_id), sqlc.arg(role), sqlc.narg(mount_parent_id), sqlc.narg(mount_name))
ON CONFLICT (namespace_id, user_id) DO UPDATE SET role = EXCLUDED.role WHERE namespace_members.role <> 'owner'
RETURNING (xmax = 0)::boolean AS inserted;

-- name: SetMountName :exec
UPDATE namespace_members SET mount_name = sqlc.arg(mount_name)
WHERE namespace_id = sqlc.arg(namespace_id) AND user_id = sqlc.arg(user_id);

-- name: GetUserByEmailForShare :one
SELECT id, root_namespace_id FROM users WHERE lower(email) = lower(sqlc.arg(email));

-- name: GetUserRoot :one
SELECT root_namespace_id FROM users WHERE id = $1;

-- name: ListMembers :many
SELECT m.user_id, u.email, u.display_name, m.role, m.created_at
FROM namespace_members m JOIN users u ON u.id = m.user_id
WHERE m.namespace_id = $1
ORDER BY m.role = 'owner' DESC, lower(u.display_name), lower(u.email);

-- name: GetMember :one
SELECT m.user_id, u.email, u.display_name, m.role, m.created_at
FROM namespace_members m JOIN users u ON u.id = m.user_id
WHERE m.namespace_id = sqlc.arg(namespace_id) AND m.user_id = sqlc.arg(user_id);

-- name: SetMemberRole :exec
UPDATE namespace_members SET role = sqlc.arg(role) WHERE namespace_id = sqlc.arg(namespace_id) AND user_id = sqlc.arg(user_id);

-- name: DeleteMember :execrows
DELETE FROM namespace_members WHERE namespace_id = sqlc.arg(namespace_id) AND user_id = sqlc.arg(user_id) AND role <> 'owner';

-- name: DeleteMounts :many
-- Removes a user's mount rows of a namespace (live or trashed) from their root.
DELETE FROM files WHERE namespace_id = sqlc.arg(root_namespace_id) AND mount_namespace_id = sqlc.arg(mount_namespace_id)
RETURNING id;

-- name: ListSharedWithMe :many
-- Shared namespaces the user belongs to, owned ones included; mount_id is empty when the mount is gone or trashed.
SELECT m.namespace_id, m.role, n.encrypted, o.display_name AS owner_display_name,
       COALESCE(f.id::text, '')::text AS mount_id, COALESCE(f.name, m.mount_name, '')::text AS mount_name
FROM namespace_members m
JOIN namespaces n ON n.id = m.namespace_id AND n.kind = 'shared'
JOIN users o ON o.id = n.owner_id
JOIN users me ON me.id = m.user_id
LEFT JOIN files f ON f.mount_namespace_id = m.namespace_id AND f.namespace_id = me.root_namespace_id AND f.deleted_at IS NULL
WHERE m.user_id = $1
ORDER BY lower(COALESCE(f.name, m.mount_name, '')), m.namespace_id;
