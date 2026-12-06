-- name: InsertRefreshToken :exec
INSERT INTO refresh_tokens (user_id, device_id, token_hash, family_id, expires_at)
VALUES (sqlc.arg(user_id), sqlc.arg(device_id), sqlc.arg(token_hash), sqlc.arg(family_id), sqlc.arg(expires_at));

-- name: GetRefreshTokenForUpdate :one
SELECT rt.id, rt.user_id, rt.device_id, rt.family_id, rt.expires_at, rt.revoked_at,
       d.platform, d.revoked_at AS device_revoked_at
FROM refresh_tokens rt JOIN devices d ON d.id = rt.device_id
WHERE rt.token_hash = $1
FOR UPDATE OF rt;

-- name: RevokeRefreshToken :exec
UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1;

-- name: RevokeFamily :exec
UPDATE refresh_tokens SET revoked_at = now() WHERE family_id = $1 AND revoked_at IS NULL;

-- name: RevokeDeviceTokens :exec
UPDATE refresh_tokens SET revoked_at = now() WHERE device_id = $1 AND revoked_at IS NULL;

-- name: RevokeFamilyByToken :exec
UPDATE refresh_tokens SET revoked_at = now()
WHERE family_id = (SELECT t.family_id FROM refresh_tokens t WHERE t.token_hash = $1) AND revoked_at IS NULL;
