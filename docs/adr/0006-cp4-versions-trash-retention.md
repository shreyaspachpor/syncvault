# ADR 0006: CP4 versions, trash and retention

- Status: Accepted (made autonomously while the user was away; listed for their review)
- Date: 2026-12-07

## Context

CP4 adds `ListVersions`, `RestoreVersion`, `ListTrash`, `RestoreFromTrash` and permanent delete, plus a job enforcing the spec's retention policy (trash kept 30 days; every version for 30 days, then the newest 50 per file). Once trash is purged for real, a live file sitting under a deleted folder would be destroyed with it, so the tree invariant "a deleted folder has no live descendants" now protects data.

## Decision

- **Restore without bytes.** `RestoreVersion` inserts version n+1 (`origin = restore`), copies the old version's `version_chunks` rows and adds one reference per row to `chunks.ref_count`. Nothing touches storage, and `used_bytes` doesn't change, since every chunk is already stored.
- **Trash is the soft-deleted rows.** A deleted subtree shares one `deleted_at` (CP2). `ListTrash` shows only top-level items: their parent is live, gone, or was deleted at a different time. `purge_at = deleted_at + 30 days`, and `original_path` comes from the ancestors.
- **Restoring from the trash** brings back the item plus everything deleted with it (same `deleted_at`). Items deleted earlier stay in the trash. If the item's parent is still deleted, it is restored to the namespace root. If its name is now taken, it becomes `name (restored YYYY-MM-DD HHmm).ext` (UTC, a counter for repeats), sharing the suffix rules with conflicted copies.
- **Permanent delete** (`Delete` with `permanent = true`) only accepts items already in the trash. It removes the subtree's rows and decrements chunk ref_counts in the same statement. Objects are left for chunk GC (CP9), which deletes a chunk once its `ref_count` has been 0 for 24 hours. Every decrement stamps `last_referenced_at`, so the 24-hour grace period starts then.
- **One namespace lock for tree writes.** `CreateFolder`, `Move`, `Delete`, `RestoreFromTrash`, permanent delete and `CommitUpload` all take the per-namespace advisory transaction lock (CP2 used it only for `Move`). Writers that add a child re-check under the lock that the parent is still live. This closes a CP2 race where a folder created or committed into a folder being deleted stayed live but invisible. Cost: tree writes in one namespace are serialised; each is a short transaction.
- **Purges never remove live rows.** Permanent delete walks only through deleted rows, so if the invariant were ever broken, the parent's foreign key fails the statement instead of losing a file. The retention purge skips deleted ancestors of any live file, so one bad row can't wedge the job.
- **Retention job in-process.** A goroutine in the server runs `retention.RunOnce` at start and then every `RETENTION_INTERVAL` (default 1h). A Postgres advisory lock (`pg_try_advisory_xact_lock`) makes only one instance run it at a time. Trash and versions share the 30-day cutoff, and the current version is never pruned. It moves to the background-workers process with chunk GC in CP9.

## Consequences

- The ref_count invariant (`chunks.ref_count` = number of `version_chunks` rows referring to it) holds after restore, permanent delete, trash purge and version pruning. The integration tests check it, and CP9's weekly mark-and-sweep can rely on it.
- `change_log` rows for restore and delete are still to come in CP5. Their places are marked in the code.
- Version pruning ranks every version in one query (a marked shortcut); batch it per file or index `file_versions.created_at` if the table grows large.
- `docs/requirements.md` needs no table changes. `Delete.permanent` and the four RPCs are named in the spec's FileService row.
