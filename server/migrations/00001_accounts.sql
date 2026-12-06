-- +goose Up
CREATE TABLE users (
    id                uuid PRIMARY KEY DEFAULT uuidv7(),
    email             text NOT NULL,
    password_hash     text, -- NULL for passkey-only accounts (ADR 0002)
    display_name      text NOT NULL,
    root_namespace_id uuid, -- set in the sign-up transaction, right after the namespace is created
    quota_bytes       bigint NOT NULL DEFAULT 5368709120,
    used_bytes        bigint NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE namespaces (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    kind       text NOT NULL CHECK (kind IN ('root', 'shared')),
    owner_id   uuid NOT NULL REFERENCES users (id),
    encrypted  boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE users ADD CONSTRAINT users_root_namespace_fk FOREIGN KEY (root_namespace_id) REFERENCES namespaces (id);

CREATE TABLE namespace_members (
    namespace_id    uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    user_id         uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role            text NOT NULL CHECK (role IN ('owner', 'editor', 'viewer')),
    mount_parent_id uuid, -- FK to files is added in CP2
    mount_name      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (namespace_id, user_id)
);

CREATE TABLE devices (
    id             uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id        uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name           text NOT NULL,
    platform       text NOT NULL,
    client_version text NOT NULL DEFAULT '',
    last_seen_at   timestamptz NOT NULL DEFAULT now(),
    revoked_at     timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX devices_user_id_idx ON devices (user_id);

CREATE TABLE refresh_tokens (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    device_id  uuid NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE, -- sha256 of the token; the token itself is never stored
    family_id  uuid NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX refresh_tokens_family_id_idx ON refresh_tokens (family_id);
CREATE INDEX refresh_tokens_device_id_idx ON refresh_tokens (device_id);

CREATE TABLE passkeys (
    id               uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id          uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    credential_id    bytea NOT NULL UNIQUE,
    public_key       bytea NOT NULL,
    sign_count       bigint NOT NULL DEFAULT 0,
    transports       text[] NOT NULL DEFAULT '{}',
    aaguid           bytea NOT NULL,
    backup_eligible  boolean NOT NULL,
    backup_state     boolean NOT NULL,
    attestation_type text NOT NULL DEFAULT '',
    name             text NOT NULL,
    last_used_at     timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX passkeys_user_id_idx ON passkeys (user_id);

-- In-flight WebAuthn ceremonies; each row is consumed once and expires after 5 minutes.
CREATE TABLE webauthn_challenges (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id    uuid REFERENCES users (id) ON DELETE CASCADE,
    session    jsonb NOT NULL,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE webauthn_challenges;
DROP TABLE passkeys;
DROP TABLE refresh_tokens;
DROP TABLE devices;
DROP TABLE namespace_members;
ALTER TABLE users DROP CONSTRAINT users_root_namespace_fk;
DROP TABLE namespaces;
DROP TABLE users;
