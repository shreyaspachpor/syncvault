-- End-to-end encrypted vaults (CP11, ADR 0010). The server stores wrapped secrets and public keys only.

-- name: InsertUserKeys :execrows
-- Zero rows when the user already set up keys.
INSERT INTO user_keys (user_id, public_key, encrypted_private_key, kdf_salt, kdf_params, recovery_encrypted_private_key)
VALUES (sqlc.arg(user_id), sqlc.arg(public_key), sqlc.arg(encrypted_private_key), sqlc.arg(kdf_salt),
        sqlc.arg(kdf_params)::jsonb, sqlc.arg(recovery_encrypted_private_key))
ON CONFLICT (user_id) DO NOTHING;

-- name: GetUserKeys :one
SELECT public_key, encrypted_private_key, kdf_salt, kdf_params::text AS kdf_params, recovery_encrypted_private_key
FROM user_keys WHERE user_id = $1;

-- name: UpdatePassphraseWrap :execrows
UPDATE user_keys SET encrypted_private_key = sqlc.arg(encrypted_private_key), kdf_salt = sqlc.arg(kdf_salt),
    kdf_params = sqlc.arg(kdf_params)::jsonb, updated_at = now()
WHERE user_id = sqlc.arg(user_id);

-- name: GetPublicKeyByEmail :one
SELECT u.id, k.public_key FROM users u JOIN user_keys k ON k.user_id = u.id WHERE lower(u.email) = lower(sqlc.arg(email));

-- name: HasUserKeys :one
SELECT EXISTS (SELECT 1 FROM user_keys WHERE user_id = $1);

-- name: CreateVaultNamespace :exec
INSERT INTO namespaces (id, kind, owner_id, encrypted) VALUES (sqlc.arg(id), 'shared', sqlc.arg(owner_id), true);

-- name: UpsertNamespaceKey :exec
INSERT INTO namespace_keys (namespace_id, user_id, wrapped_key)
VALUES (sqlc.arg(namespace_id), sqlc.arg(user_id), sqlc.arg(wrapped_key))
ON CONFLICT (namespace_id, user_id) DO UPDATE SET wrapped_key = EXCLUDED.wrapped_key;

-- name: GetNamespaceKey :one
-- encrypted, and the caller's wrapped key (empty when there is none).
SELECT n.encrypted, COALESCE(k.wrapped_key, ''::bytea)::bytea AS wrapped_key
FROM namespaces n LEFT JOIN namespace_keys k ON k.namespace_id = n.id AND k.user_id = sqlc.arg(user_id)
WHERE n.id = sqlc.arg(namespace_id);

-- name: HasNamespaceKey :one
SELECT EXISTS (SELECT 1 FROM namespace_keys WHERE namespace_id = $1 AND user_id = $2);

-- name: DeleteNamespaceKey :exec
DELETE FROM namespace_keys WHERE namespace_id = $1 AND user_id = $2;

-- name: IsNamespaceEncrypted :one
SELECT encrypted FROM namespaces WHERE id = $1;
