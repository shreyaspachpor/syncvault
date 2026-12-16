-- +goose Up
-- Chunk GC (CP9): the sweep looks for unreferenced chunks, and the mark-and-sweep recounts by chunk hash.
CREATE INDEX chunks_unreferenced_idx ON chunks (last_referenced_at) WHERE ref_count = 0;
CREATE INDEX version_chunks_hash_idx ON version_chunks (chunk_hash);

-- +goose Down
DROP INDEX version_chunks_hash_idx;
DROP INDEX chunks_unreferenced_idx;
