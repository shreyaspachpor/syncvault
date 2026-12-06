-- +goose Up
CREATE TABLE files (
    id              uuid PRIMARY KEY DEFAULT uuidv7(),
    namespace_id    uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    parent_id       uuid REFERENCES files (id), -- NULL at the namespace root; always in the same namespace
    name            text NOT NULL, -- NFC, validated by the server
    is_dir          boolean NOT NULL,
    current_version bigint NOT NULL DEFAULT 0, -- 0 for folders
    size            bigint NOT NULL DEFAULT 0,
    deleted_at      timestamptz, -- a deleted subtree shares one timestamp
    created_at      timestamptz NOT NULL DEFAULT now()
);
-- Names are unique case-insensitively among the live children of a folder.
CREATE UNIQUE INDEX files_name_key ON files (namespace_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name))
    WHERE deleted_at IS NULL;
CREATE INDEX files_parent_id_idx ON files (parent_id);

CREATE TABLE file_versions (
    id                uuid PRIMARY KEY DEFAULT uuidv7(),
    file_id           uuid NOT NULL REFERENCES files (id) ON DELETE CASCADE,
    version_no        bigint NOT NULL,
    size              bigint NOT NULL,
    content_hash      text NOT NULL, -- BLAKE3 hex of the ordered chunk hash list
    created_by_user   uuid REFERENCES users (id) ON DELETE SET NULL,
    created_by_device uuid REFERENCES devices (id) ON DELETE SET NULL,
    origin            text NOT NULL CHECK (origin IN ('upload', 'restore', 'conflict')),
    created_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (file_id, version_no)
);

CREATE TABLE version_chunks (
    version_id uuid NOT NULL REFERENCES file_versions (id) ON DELETE CASCADE,
    idx        integer NOT NULL,
    chunk_hash text NOT NULL,
    "offset"   bigint NOT NULL,
    length     bigint NOT NULL,
    PRIMARY KEY (version_id, idx)
);

-- Dedup is per namespace. stored_size/encoding describe the object as stored (ADR 0005).
CREATE TABLE chunks (
    namespace_id       uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    hash               text NOT NULL,
    size               bigint NOT NULL,
    stored_size        bigint NOT NULL,
    encoding           text NOT NULL CHECK (encoding IN ('raw', 'zstd')),
    storage_key        text NOT NULL,
    ref_count          bigint NOT NULL DEFAULT 0,
    last_referenced_at timestamptz NOT NULL DEFAULT now(),
    created_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (namespace_id, hash)
);

CREATE TABLE upload_sessions (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    namespace_id uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    device_id    uuid NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    file_id      uuid REFERENCES files (id) ON DELETE CASCADE, -- NULL for new files
    parent_id    uuid REFERENCES files (id) ON DELETE CASCADE,
    name         text NOT NULL DEFAULT '',
    base_version bigint NOT NULL DEFAULT 0,
    size         bigint NOT NULL,
    chunk_list   jsonb NOT NULL,
    status       text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'committed', 'aborted')),
    result       jsonb, -- the CommitUpload response, returned again on a repeated commit
    expires_at   timestamptz NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);

-- Not in the spec's table list (ADR 0005): responses of mutating RPCs, replayed for a repeated idempotency_key.
CREATE TABLE idempotency_keys (
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    key        text NOT NULL,
    procedure  text NOT NULL,
    response   bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, key)
);

ALTER TABLE namespace_members ADD CONSTRAINT namespace_members_mount_parent_fk
    FOREIGN KEY (mount_parent_id) REFERENCES files (id);

-- One row shape for FileInfo: the file plus its current version's hash and time.
CREATE VIEW file_info AS
SELECT f.id, f.namespace_id, f.parent_id, f.name, f.is_dir, f.size, f.current_version, f.deleted_at, f.created_at,
       COALESCE(v.content_hash, '')::text AS content_hash,
       COALESCE(v.created_at, f.created_at)::timestamptz AS modified_at
FROM files f
LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_no = f.current_version;

-- +goose Down
DROP VIEW file_info;
ALTER TABLE namespace_members DROP CONSTRAINT namespace_members_mount_parent_fk;
DROP TABLE idempotency_keys;
DROP TABLE upload_sessions;
DROP TABLE chunks;
DROP TABLE version_chunks;
DROP TABLE file_versions;
DROP TABLE files;
