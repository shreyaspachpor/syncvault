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
INSERT INTO namespace_keys (namespace_id, user_id, epoch, wrapped_key)
VALUES (sqlc.arg(namespace_id), sqlc.arg(user_id), sqlc.arg(epoch), sqlc.arg(wrapped_key))
ON CONFLICT (namespace_id, user_id, epoch) DO UPDATE SET wrapped_key = EXCLUDED.wrapped_key;

-- name: GetNamespaceEpoch :one
-- encrypted, the current key epoch and whether a rotation is owed after a member left.
SELECT encrypted, key_epoch, rotation_required FROM namespaces WHERE id = $1;

-- name: LockNamespaceEpoch :one
-- Read the epoch and block a rotation or a removal until the transaction ends.
SELECT key_epoch, rotation_required FROM namespaces WHERE id = $1 FOR SHARE;

-- name: MarkRotationRequired :exec
-- A member left a vault: nothing more may be committed under the old key. Takes the row lock exclusively.
UPDATE namespaces SET rotation_required = true WHERE id = $1 AND encrypted;

-- name: MarkRotationRequiredForUser :exec
-- Account deletion: every vault the user was a member of (their own namespaces are deleted outright).
UPDATE namespaces SET rotation_required = true
WHERE encrypted AND id IN (SELECT namespace_id FROM namespace_members WHERE user_id = $1);

-- name: BumpNamespaceEpoch :execrows
-- Compare-and-set: zero rows when someone else rotated first.
UPDATE namespaces SET key_epoch = sqlc.arg(new_epoch), rotation_required = false WHERE id = sqlc.arg(id) AND key_epoch = sqlc.arg(new_epoch) - 1 AND encrypted;

-- name: ListMemberKeys :many
-- The caller's sealed key for every epoch they hold.
SELECT epoch, wrapped_key FROM namespace_keys WHERE namespace_id = $1 AND user_id = $2 ORDER BY epoch;

-- name: ListVaultMembers :many
-- Every member with the public key a vault key can be sealed to (null when they never set up encryption).
SELECT m.user_id, m.role, k.public_key
FROM namespace_members m LEFT JOIN user_keys k ON k.user_id = m.user_id
WHERE m.namespace_id = $1 ORDER BY m.user_id;

-- name: HasNamespaceKey :one
-- Whether the user holds the vault's current key.
SELECT EXISTS (SELECT 1 FROM namespace_keys k JOIN namespaces n ON n.id = k.namespace_id AND n.key_epoch = k.epoch
               WHERE k.namespace_id = $1 AND k.user_id = $2);

-- name: DeleteNamespaceKey :exec
DELETE FROM namespace_keys WHERE namespace_id = $1 AND user_id = $2;

-- name: IsNamespaceEncrypted :one
SELECT encrypted FROM namespaces WHERE id = $1;
