-- Public links (CP8).

-- name: CreateLink :one
INSERT INTO public_links (token_hash, file_id, created_by, password_hash, expires_at, max_downloads)
VALUES (sqlc.arg(token_hash), sqlc.arg(file_id), sqlc.arg(created_by), sqlc.narg(password_hash), sqlc.narg(expires_at), sqlc.arg(max_downloads))
RETURNING id;

-- name: ListLinks :many
SELECT l.id, l.file_id, f.name AS file_name, f.is_dir, (l.password_hash IS NOT NULL)::boolean AS has_password,
       l.expires_at, l.max_downloads, l.download_count, l.created_at, (l.revoked_at IS NOT NULL)::boolean AS revoked
FROM public_links l JOIN files f ON f.id = l.file_id
WHERE l.created_by = sqlc.arg(created_by) AND (sqlc.narg(file_id)::uuid IS NULL OR l.file_id = sqlc.narg(file_id)::uuid)
ORDER BY l.created_at DESC;

-- name: RevokeLink :execrows
UPDATE public_links SET revoked_at = COALESCE(revoked_at, now()) WHERE id = sqlc.arg(id) AND created_by = sqlc.arg(created_by);

-- name: GetUsableLink :one
-- A link that may be opened: not revoked, not expired, under its download limit, and its file not deleted.
SELECT l.id, l.password_hash, sqlc.embed(fi)
FROM public_links l JOIN file_info fi ON fi.id = l.file_id
WHERE l.token_hash = $1 AND l.revoked_at IS NULL AND (l.expires_at IS NULL OR l.expires_at > now())
  AND (l.max_downloads = 0 OR l.download_count < l.max_downloads) AND fi.deleted_at IS NULL;

-- name: CountDownload :execrows
UPDATE public_links SET download_count = download_count + 1
WHERE id = $1 AND (max_downloads = 0 OR download_count < max_downloads);
