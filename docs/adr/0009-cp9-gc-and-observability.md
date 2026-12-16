# ADR 0009: CP9 chunk GC, scrubber and metrics

- Status: Accepted (made autonomously while the user was away; listed for their review)
- Date: 2026-12-16

## Context

The spec fixes the GC rules (24-hour grace on `ref_count = 0`, weekly mark-and-sweep, orphans after 48 hours, a daily scrubber sample) and the metrics list. It leaves open how GC stays safe next to uploads that are still in flight, how multiple server instances share the work, and what the scrubber does for encrypted namespaces.

## Decision

- **One advisory lock for all GC jobs.** Each job holds `pg_try_advisory_lock('syncvault:gc')` on a dedicated connection for its whole run and does nothing if another instance holds it. A crashed instance's lock is released with its connection.
- **Sweep.** In batches of 500: select unreferenced chunks older than `GC_GRACE` with `FOR UPDATE SKIP LOCKED`, delete their objects, then delete the rows and subtract their `stored_size` from the owners' `used_bytes` in the same transaction. A failed object delete keeps the row, so the next run retries. A commit that wants a locked chunk waits for the batch.
- **The grace period restarts when an upload relies on a chunk.** `ExistingChunks` (used by `StartUpload` and cross-namespace moves) sets `last_referenced_at = now()` on the unreferenced chunks it reports as present. A client told "you already have this chunk" has until the upload session expires (24 hours) to commit, which is the grace period, so the sweep cannot delete the object under it. `GC_GRACE` must stay at or above 24 hours.
- **Mark-and-sweep.** Recounts references per `(namespace, hash)` from `version_chunks`. It lists drifted chunks, then repairs each batch in a transaction that first locks the rows (`FOR UPDATE`) and recounts in a new statement, so a concurrent commit is either waited for or counted. A chunk that ends at 0 starts its grace period at that moment. It also counts chunks that versions reference but that have no row: reported, never repaired. Both numbers are metrics.
- **Orphans.** Lists the bucket; an object whose key parses as `{namespace_id}/{xx}/{hash}`, is older than `GC_ORPHAN_AGE` by `LastModified`, and has no `chunks` row is deleted. Keys of any other shape are never touched. This also reclaims the chunk objects of deleted accounts and the copies released by sharing (ADR 0008).
- **Scrubber.** Reads a random sample (`SCRUB_SAMPLE`) of chunks with `ref_count > 0`, decodes and checks BLAKE3 and size. Results are counted as `ok`, `corrupt` or `missing` and logged by namespace id and chunk hash only. Encrypted namespaces are skipped: their hashes are keyed and the server cannot verify them (CP11).
- **Schedule.** Sweep every `GC_INTERVAL` (1h); mark-and-sweep, orphans and scrubber start 5 minutes after boot and then repeat every `GC_MARK_SWEEP_INTERVAL` (weekly), `GC_ORPHAN_INTERVAL` and `SCRUB_INTERVAL` (daily). The schedule is not persisted; every job is idempotent.
- **Migration 00005** adds a partial index on unreferenced chunks and an index on `version_chunks(chunk_hash)`; no table changes.
- **Metrics** use `prometheus/client_golang` on `/metrics` of the API port. Labels are procedure names, Connect codes, job names and scrub results only. Upload bytes are counted at commit (clients PUT chunks straight to the store); download bytes when a download plan is issued, and as streamed for public links. Dedup and compression ratios, chunk count and stored bytes come from one aggregate query every 30 seconds.

## Consequences

- A commit that starts, stalls for more than 24 hours with a reused unreferenced chunk, and then commits can still race a sweep; the session has expired by then, so the commit is refused first.
- `/metrics` is on the public port; production (CP10) must not route it through the proxy.
- Orphan cleanup lists the whole bucket, so it is O(objects); daily is fine at this scale.
