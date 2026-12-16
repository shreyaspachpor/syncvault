-- +goose Up
-- Where the paged GC jobs stopped: the orphan cleanup's last bucket key and the scrubber's last (namespace, hash).
-- A row here, not Valkey, so the position survives a cache flush and is transactional with nothing else to lose.
CREATE TABLE gc_cursors (
    name       text PRIMARY KEY,
    position   text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE gc_cursors;
