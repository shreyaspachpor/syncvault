-- +goose Up
-- Append-only per-namespace change log (spec "Pull: change log and cursor"). Rows are written in the same
-- transaction as the tree change and always under the namespace tree lock, so within a namespace seq order
-- equals commit order and a cursor never skips a row that commits later.
CREATE TABLE change_log (
    seq             bigserial PRIMARY KEY,
    namespace_id    uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    file_id         uuid NOT NULL, -- no FK: purged files keep their history until compaction
    action          text NOT NULL CHECK (action IN ('create', 'update', 'move', 'delete', 'restore')),
    version_no      bigint NOT NULL DEFAULT 0,
    actor_device_id uuid, -- NULL for server jobs
    at              timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX change_log_namespace_seq_idx ON change_log (namespace_id, seq);
CREATE INDEX change_log_at_idx ON change_log (at);

-- The highest seq compaction has removed per namespace: a cursor below it gets CURSOR_EXPIRED.
CREATE TABLE change_log_floor (
    namespace_id    uuid PRIMARY KEY REFERENCES namespaces (id) ON DELETE CASCADE,
    deleted_through bigint NOT NULL
);

-- Where each device has read up to: the last seq ListChanges delivered to it.
CREATE TABLE device_cursors (
    device_id    uuid NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    namespace_id uuid NOT NULL REFERENCES namespaces (id) ON DELETE CASCADE,
    last_seq     bigint NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, namespace_id)
);

-- +goose Down
DROP TABLE device_cursors;
DROP TABLE change_log_floor;
DROP TABLE change_log;
