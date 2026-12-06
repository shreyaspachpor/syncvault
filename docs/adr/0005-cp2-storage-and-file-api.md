# ADR 0005: CP2 storage and file API decisions

- Status: Accepted (made autonomously while the user was away; listed for their review)
- Date: 2026-12-07

## Context

CP2 adds `FileService` and `UploadService` over Postgres and SeaweedFS. The spec fixes the tables, the object layout and the upload protocol, but leaves several implementation choices open. Where it says to ask first (new dependencies, data-model additions), these were decided under the "simplest option that keeps the sync invariants" rule and recorded here.

## Decision

- **CP2 uses the real chunked protocol.** `StartUpload`/`CommitUpload` take the ordered chunk list from the start, rather than a throwaway one-chunk-per-file version. CP3 then adds resumable uploads in the web app and the delta-sync benchmark on top. The per-chunk limit is `chunker.MaxSize` (4 MiB), and encodings are `compress.Raw`/`compress.Zstd`. The server rejects zstd unless it saves at least 5%, the same rule as `compress.Encode`.
- **Presigned URLs go through a same-origin proxy.** The server signs chunk URLs for `S3_PUBLIC_ENDPOINT` and makes its own calls to `S3_ENDPOINT`. In dev the public endpoint is the Vite server (`http://localhost:5173`), which proxies `/syncvault-chunks/*` to SeaweedFS with the `Host` header unchanged; in production Caddy does the same. Browsers therefore PUT and GET chunks same-origin, with no CORS setup on the store. Verified: SeaweedFS 4.56 accepts a URL signed for `localhost:5173` when it receives `Host: localhost:5173` on :8333, and rejects any other host (403). The default is `S3_PUBLIC_ENDPOINT = S3_ENDPOINT`, for desktop clients and tests that reach the store directly.
- **Transport checksum.** Each `ChunkRef` carries the base64 SHA-256 of the stored bytes. It is signed into the presigned PUT as `x-amz-checksum-sha256`, alongside `x-amz-meta-enc`, and both come back in `ChunkUpload.headers`. Verified: SeaweedFS 4.56 rejects a mismatching body with `400 BadDigest`. Browsers compute SHA-256 with WebCrypto; MD5, which they lack, is not needed.
- **New table `idempotency_keys`** (user_id, key, procedure, response bytea, created_at), not in the spec's table list. It stores the marshalled response of `CreateFolder`, `Move`, `Delete` and `StartUpload` per (user, key) for 24 hours. The same key on a different procedure is `InvalidArgument`. Expired rows are purged lazily on the next insert by that user. Known limit: two *concurrent* requests with the same new key both run; the first stored response wins. `CommitUpload` needs no key, because a session commits once and a repeat returns `upload_sessions.result`.
- **Columns beyond the spec's lists:**
  - `chunks.stored_size` and `chunks.encoding`, so download plans and `used_bytes` need no `HeadObject`.
  - `upload_sessions.size` and `upload_sessions.result`, the latter for the idempotent commit.
  - `version_chunks."offset"` is quoted because `offset` is reserved in SQL.
  - A `file_info` view (files plus their current version's `content_hash` and time) gives every query one `FileInfo` row shape. `modified_at` is the current version's time, or the folder's creation time.
- **Chunk encoding races.** Two sessions may upload the same new chunk with different encodings. At commit the server records the object as it is (from `HeadObject`). Clients must still decode using the GET response's `x-amz-meta-enc` header, which is authoritative over the plan's `encoding` field.
- **Soft delete.** `Delete` marks the item and its whole subtree with one `deleted_at` (the transaction time), so CP4's trash can restore exactly that subtree. A deleted name is free again at once: uniqueness only covers live rows.
- **Names.** Names are NFC-normalised with `golang.org/x/text/unicode/norm`, a new direct dependency from the Go team that was already in the module graph. Validation: at most 255 bytes, no `/` or NUL, not `.` or `..`, valid UTF-8. Uniqueness is `lower(name)` per folder among live rows, through a partial unique index; inserts use `ON CONFLICT … DO NOTHING` so a clash is `NAME_TAKEN` without aborting the transaction.
- **Conflicted copies (the two CP2 rules).** A commit on a stale `base_version`, or a new file whose name is taken, is saved as `name (conflicted copy from <device> <YYYY-MM-DD HHmm>).ext`.
  - The time is in UTC.
  - The extension is the part after the last dot, unless that dot starts the name (`.bashrc` has none).
  - `/` in device names becomes `-`.
  - The base is shortened on a rune boundary to fit 255 bytes.
  - A clash within the same minute adds a counter: `… 2026-12-07 0130 2).ext`.
  - The copy's version has `origin = conflict`.
- **Edits to a deleted file** return `FailedPrecondition` in CP2, and the client keeps its local file. CP7 implements "edit wins: the file is restored".
- **Moves.** Moves within a namespace take a per-namespace advisory lock, so two concurrent folder moves cannot form a cycle; moving a folder into its own subtree is `InvalidArgument`. Moving between namespaces arrives with sharing in CP8.
- **Authorisation.** Every RPC resolves membership first. Anything the caller is not a member of is `NotFound`, so its existence is not revealed. Viewers get `PermissionDenied` on writes.
- **Quota and change log.** `used_bytes` grows by the stored size of chunks new to the namespace, in the commit transaction; enforcement (`QUOTA_EXCEEDED`) is CP8. `change_log` rows are CP5; the code marks where they go.
- **Request size.** `UploadService` accepts requests up to 48 MiB, because a 50 GiB file is up to ~205,000 chunk refs. Every other service keeps the 1 MiB limit.

## Consequences

- No CORS configuration on any store; switching to Garage or a cloud bucket only needs the proxy path and `S3_PUBLIC_ENDPOINT`.
- Corrupted chunk uploads are rejected by the store itself, before the server ever records them.
- One extra table and a few extra columns beyond the spec, all listed above.
- Expired upload sessions, idempotency keys and orphaned objects are cleaned up lazily or by the CP9 workers.
