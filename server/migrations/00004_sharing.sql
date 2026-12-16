-- +goose Up
-- A mount is a folder row in a member's tree that stands for a whole shared namespace (ADR 0008). The owner's
-- mount is the shared folder's own row, so its id and path do not change; a member's mount sits at the top of
-- their root. The files row is the source of truth; namespace_members.mount_* record where it was created.
ALTER TABLE files ADD COLUMN mount_namespace_id uuid REFERENCES namespaces (id) ON DELETE CASCADE;
CREATE UNIQUE INDEX files_mount_key ON files (namespace_id, mount_namespace_id) WHERE mount_namespace_id IS NOT NULL;

-- Purging the folder a mount was created in must not fail on this informational pointer.
ALTER TABLE namespace_members DROP CONSTRAINT namespace_members_mount_parent_fk;
ALTER TABLE namespace_members ADD CONSTRAINT namespace_members_mount_parent_fk
    FOREIGN KEY (mount_parent_id) REFERENCES files (id) ON DELETE SET NULL;

CREATE OR REPLACE VIEW file_info AS
SELECT f.id, f.namespace_id, f.parent_id, f.name, f.is_dir, f.size, f.current_version, f.deleted_at, f.created_at,
       COALESCE(v.content_hash, '')::text AS content_hash,
       COALESCE(v.created_at, f.created_at)::timestamptz AS modified_at,
       f.mount_namespace_id
FROM files f
LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_no = f.current_version;

CREATE TABLE public_links (
    id             uuid PRIMARY KEY DEFAULT uuidv7(),
    token_hash     bytea NOT NULL UNIQUE, -- sha256 of the token; the token is shown once and never stored
    file_id        uuid NOT NULL REFERENCES files (id) ON DELETE CASCADE,
    created_by     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    password_hash  text, -- argon2id; NULL when the link has no password
    expires_at     timestamptz,
    max_downloads  bigint NOT NULL DEFAULT 0, -- 0 means unlimited
    download_count bigint NOT NULL DEFAULT 0,
    revoked_at     timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX public_links_created_by_idx ON public_links (created_by);
CREATE INDEX public_links_file_id_idx ON public_links (file_id);

-- +goose Down
DROP TABLE public_links;
DROP VIEW file_info;
CREATE VIEW file_info AS
SELECT f.id, f.namespace_id, f.parent_id, f.name, f.is_dir, f.size, f.current_version, f.deleted_at, f.created_at,
       COALESCE(v.content_hash, '')::text AS content_hash,
       COALESCE(v.created_at, f.created_at)::timestamptz AS modified_at
FROM files f
LEFT JOIN file_versions v ON v.file_id = f.id AND v.version_no = f.current_version;
ALTER TABLE namespace_members DROP CONSTRAINT namespace_members_mount_parent_fk;
ALTER TABLE namespace_members ADD CONSTRAINT namespace_members_mount_parent_fk
    FOREIGN KEY (mount_parent_id) REFERENCES files (id);
DROP INDEX files_mount_key;
ALTER TABLE files DROP COLUMN mount_namespace_id;
