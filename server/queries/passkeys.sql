-- name: CreatePasskey :exec
INSERT INTO passkeys (user_id, credential_id, public_key, sign_count, transports, aaguid,
                      backup_eligible, backup_state, attestation_type, name)
VALUES (sqlc.arg(user_id), sqlc.arg(credential_id), sqlc.arg(public_key), sqlc.arg(sign_count),
        sqlc.arg(transports), sqlc.arg(aaguid), sqlc.arg(backup_eligible), sqlc.arg(backup_state),
        sqlc.arg(attestation_type), sqlc.arg(name));

-- name: ListPasskeys :many
SELECT * FROM passkeys WHERE user_id = $1 ORDER BY created_at;

-- name: GetPasskeyUser :one
SELECT user_id FROM passkeys WHERE credential_id = $1;

-- name: UpdatePasskeyUse :exec
UPDATE passkeys SET sign_count = sqlc.arg(sign_count), backup_state = sqlc.arg(backup_state), last_used_at = now()
WHERE credential_id = sqlc.arg(credential_id);

-- name: CreateChallenge :one
INSERT INTO webauthn_challenges (user_id, session, expires_at)
VALUES (sqlc.narg(user_id), sqlc.arg(session), now() + interval '5 minutes')
RETURNING id;

-- TakeChallenge consumes a challenge: it can be used once, and only before it expires.
-- name: TakeChallenge :one
DELETE FROM webauthn_challenges WHERE id = $1 AND expires_at > now() RETURNING user_id, session;

-- name: PurgeExpiredChallenges :exec
DELETE FROM webauthn_challenges WHERE expires_at <= now();
