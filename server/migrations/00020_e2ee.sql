-- +goose Up
-- End-to-end encrypted vaults (ADR 0010). Migration numbers jump by 10 so a parallel checkpoint can add its own.

-- One row per user who set up encryption. Everything here is public or already wrapped on the client.
CREATE TABLE user_keys (
    user_id                        uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    public_key                     bytea NOT NULL,           -- X25519
    encrypted_private_key          bytea NOT NULL,           -- sealed under the Argon2id(passphrase) key
    kdf_salt                       bytea NOT NULL,
    kdf_params                     jsonb NOT NULL,
    recovery_encrypted_private_key bytea NOT NULL,           -- sealed under the recovery key
    created_at                     timestamptz NOT NULL DEFAULT now(),
    updated_at                     timestamptz NOT NULL DEFAULT now()
);

-- A vault's key sealed (crypto_box_seal) to each member's public key.
CREATE TABLE namespace_keys (
    namespace_id uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    wrapped_key  bytea NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (namespace_id, user_id)
);

-- +goose Down
DROP TABLE namespace_keys;
DROP TABLE user_keys;
