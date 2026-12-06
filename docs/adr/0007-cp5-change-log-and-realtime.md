# ADR 0007: CP5 change log and realtime decisions

- Status: Accepted (made autonomously while the user was away; listed for their review)
- Date: 2026-12-07

## Context

CP5 adds `SyncService`: a per-namespace change log with device cursors (`ListChanges`), a push stream (`WatchChanges`) fanned out between server instances through Valkey, and Merkle folder hashes (`GetTreeHash`). The spec fixes the tables, channels and timings. The choices below fill in what it leaves open.

## Decision

- **Seq order equals commit order within a namespace.** Every `change_log` insert happens in the mutation's transaction *while it holds the namespace tree lock* (`LockNamespaceTree`). A cursor therefore never skips a row that commits later with a lower seq. `RestoreVersion` now takes the tree lock before the file row lock (the same order as `CommitUpload`), and the retention purge locks every affected namespace in sorted order.
- **Rows written:**
  - `CreateFolder` writes `create`. `CommitUpload` writes `create` for version 1 or a conflicted copy, otherwise `update`. `Move` writes `move`, and `RestoreVersion` writes `update` with the new version_no.
  - Soft delete, permanent delete and the retention purge write one `delete` per subtree item: the subtree queries now `RETURNING id`. `RestoreFromTrash` writes one `restore` per item.
  - Server jobs leave `actor_device_id` NULL.
  - `change_log.file_id` has no foreign key, so purged files keep their history until compaction.
- **Compaction floor.** New table `change_log_floor(namespace_id, deleted_through)`, not in the spec's list. The retention job deletes rows older than 90 days and raises the floor in the same statement. `ListChanges` reads the floor *after* the page, so a concurrent compaction can't silently drop rows. `since_seq < deleted_through` returns `out_of_range` with `CURSOR_EXPIRED`. `CurrentSeq` = max(latest row, floor), so a fully compacted namespace still reports its seq.
- **`device_cursors.last_seq`** stores the last seq delivered by `ListChanges`, upserted on every call. The spec's other columns (`updated_at`, `created_at`) are added.
- **Fan-out:**
  - Each instance holds one dedicated Valkey connection with `PSUBSCRIBE ns:*:changed device:*:revoked`. It is opened lazily with the first stream and reconnects with backoff.
  - A new stream waits until that subscription is confirmed. It then sends each watched namespace's current seq as its first events, so nothing between "subscribed" and "first event" is lost, and the client learns the stream is live.
  - Each stream keeps only the latest seq per namespace (coalescing), signalled through a 1-slot channel, so the hub never blocks on a slow client.
  - `Hub.Open()` counts open streams for the CP9 gauge.
- **Revocation.** `RevokeDevice` publishes `device:{id}:revoked`, and every instance closes that device's streams with `Unauthenticated`. Each 25 s heartbeat also re-checks the device row, as a backstop if the event is lost. Each heartbeat refreshes `presence:device:{id}` (60 s TTL).
- **Client cancellation is not an error.** `auth.Internal` returns `Canceled` without an ERROR log when the request context or error is `context.Canceled`. Closed tabs and reconnects no longer log `internal error`, and a WatchChanges stream ending because the client left returns nil.
- **GetTreeHash cache.**
  - The Valkey hash `merkle:{ns}` holds field `seq` and one field per folder (`root` or the folder id), each the encoded `GetTreeHashResponse`.
  - On a miss, the whole tree is computed from one repeatable-read snapshot (seq and live rows together) and written in one `MULTI` (DEL, HSET, 24 h EXPIRE).
  - A cache whose `seq` differs from the namespace's current seq is ignored, so a computation racing a mutation can never serve a stale tree. Every mutation also deletes the key when it publishes.
  - The cache is lazy: nothing is computed until someone asks.
- **Publish failures are logged, not returned.** The transaction has committed. Watchers then catch up on their next `ListChanges` or reconnect.
- **Package name `changes`**, not `sync` (it would shadow the standard library).

## Consequences

- One Valkey connection per instance serves all streams. Throughput is bounded by `PUBLISH` per commit, which is fine at the spec's scale.
- A namespace with a very large tree recomputes it all on the first `GetTreeHash` after each change. Per-folder incremental hashing is a later optimisation if profiles show it matters.
