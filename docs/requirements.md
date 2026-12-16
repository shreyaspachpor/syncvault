# SyncVault — Project Requirements

Dec 6, 2026 · @Shreyas

## Overview

SyncVault is a self-hosted, multi-user file sync service: a desktop app keeps a folder in sync across a user's devices, and a web app (installable on a phone) lets users browse, share and restore files. Only the changed chunks of a file travel over the network, identical chunks are stored once, and every edit is kept as a version.

### Goals

- A file saved into the sync folder on one device appears on the user's other online devices within 5 seconds.
- Editing a small part of a large file uploads roughly the changed bytes, not the whole file.
- No silent data loss: concurrent edits produce a conflicted copy, never an overwrite.
- Many users, each with isolated storage, a quota, shared folders and public links.
- Runs locally with one command (`docker compose up`) and deploys to a single cloud VM.
- Every hard claim (delta sync, dedup, convergence) is proven by an automated test or a benchmark.

### Non-goals for v1

- Real-time co-editing inside a file (Google Docs style).
- Peer-to-peer sync between devices without the server.
- A native mobile app (planned as the last checkpoint).
- Signed installers and auto-update for the desktop app.

### How to use this doc

Hand this doc to Claude Code. Build strictly in the order of the Checkpoints section: each checkpoint is done when all its acceptance criteria pass, tests are green, and the work is merged to `main`. The Working agreement section at the end says how Claude Code should operate in the repo.

## Tech stack

Go runs the server and the desktop client so both share one chunking and sync library; React serves the web app on laptop and phone. Every component is open source under an OSI-approved licence. Use the latest stable version of each; rows marked stretch belong to the optional checkpoints.

| Layer | Choice | Why |
| --- | --- | --- |
| Server language | Go | Fast file I/O, hashing and concurrency; single static binary |
| API contract | ConnectRPC + Protobuf (`buf` for code generation) | One `.proto` file generates a typed Go server and TypeScript client; works from browsers |
| HTTP router | chi + `net/http` | Hosts the Connect handlers, health checks and public-link downloads |
| DB access | pgx v5 + sqlc | Type-safe SQL generated from `.sql` files, no ORM magic |
| Migrations | goose | Plain SQL migrations, run on startup in dev |
| Metadata DB | PostgreSQL 18 | Transactions make a version commit all-or-nothing; built-in uuidv7() for IDs |
| Chunk storage | SeaweedFS through the S3 API (`aws-sdk-go-v2`) | Apache 2.0, written in Go, production-ready; MinIO's open-source edition is archived. Garage works as a drop-in through the same API |
| Pub/sub, rate limits | Valkey | BSD-3 fork of Redis; fans out change notifications to every server instance |
| Realtime | Connect server streaming (`WatchChanges`) | Pushes "namespace changed" to devices and browsers without a separate WebSocket stack |
| Chunking | FastCDC, own implementation in `pkg/chunker` | Content-defined boundaries so an insert only changes nearby chunks |
| Chunk hash | BLAKE3 (`zeebo/blake3`) | Several times faster than SHA-256; tree mode allows verified streaming |
| Folder comparison | Merkle tree over the file tree | Equal root hashes mean in sync; only differing folders are walked |
| Compression | zstd (`klauspost/compress`) per chunk | Skipped when it does not shrink the chunk (photos, video) |
| Login | Passkeys (WebAuthn, `go-webauthn`) with password fallback (argon2id) | Fingerprint or Face ID login |
| Sessions | JWT access tokens + rotating refresh tokens | Short-lived access, revocable refresh |
| Logging | `log/slog` JSON | Structured logs with request IDs |
| Desktop client | Go + `syncthing/notify` + `fyne.io/systray` | Native recursive file watching (FSEvents, inotify, ReadDirectoryChangesW) and a tray icon on Windows, macOS, Linux |
| Client local state | SQLite via `modernc.org/sqlite` | Pure Go, no cgo, easy cross-compiling |
| Web app | React + TypeScript + Vite + Tailwind + TanStack Query + React Router | Standard, fast dev loop |
| Web chunking | `pkg/chunker` compiled to WebAssembly with TinyGo | Small WASM output; browser and desktop produce identical chunks, enforced by golden test vectors in CI |
| PWA | `vite-plugin-pwa` | Installable on a phone home screen |
| E2EE crypto | `golang.org/x/crypto` (XChaCha20-Poly1305, X25519, Argon2id); `libsodium-wrappers` in the web | Audited primitives, same algorithms on both sides |
| Reverse proxy | Caddy | Automatic HTTPS in production |
| Containers | Docker Compose (dev and prod files) | One command to run everything |
| CI | GitHub Actions | Lint, test with `-race`, build all binaries |
| Tests | `go test`, testing/synctest, testcontainers-go, Playwright, k6 | Unit, integration, end-to-end, load, fault injection |
| Observability | Prometheus + Grafana | Metrics and a committed dashboard |
| Transport (stretch) | QUIC / HTTP/3 via `quic-go` | Parallel chunk streams on one connection; survives Wi-Fi changes |
| Private network (stretch) | Nebula (MIT, from Slack); the server acts as its certificate authority | Reach a home server from anywhere without opening ports; replaces Tailscale |
| Offline web storage (stretch) | Origin Private File System (OPFS) | The PWA keeps real offline copies on the phone |
| Semantic search (stretch) | pgvector + an open-weights embedding model served locally (Ollama) | Search files by meaning with no paid API |
| Mobile (stretch) | Flutter | One codebase for Android and iOS |

## System architecture

Clients send only metadata and small RPCs to the API; the bytes of each chunk go straight between the device and SeaweedFS through short-lived presigned URLs, so the API never becomes a bandwidth bottleneck. API servers are stateless, so several can run behind Caddy, with Valkey fanning change notifications out between them.

```
  Desktop sync client            Web app (PWA)
  (Go daemon + tray,             (React + TS,
   native file watcher,           chunker in WASM)
   SQLite state)                       |
        |   RPC over HTTPS             |
        +--------------+---------------+.......  chunk bytes via
                       v                       :  presigned URLs
                 +-----------+                 :  (straight to storage)
                 |   Caddy   |  HTTPS, reverse proxy, load balancing
                 +-----------+                 :
                       v                       :
     +---------------------+  +--------------------+
     | API server (Go) x N |  | Background workers |
     | ConnectRPC, Watch-  |  | chunk GC, scrubber,|
     | Changes streams     |  | session cleanup    |
     +---------------------+  +--------------------+
               |                        |      :
     +---------+-----------+------------+      :
     v                     v            v      v
 +------------+      +----------+   +-------------+
 | PostgreSQL |      |  Valkey  |   |  SeaweedFS  |
 | metadata,  |      | pub/sub, |   | chunks via  |
 | versions,  |      | rate     |   | S3 API      |
 | change log |      | limits   |   |             |
 +------------+      +----------+   +-------------+
```

The dashed path is the heavy traffic; everything through Caddy is small and fast.

### Request paths

1. **Upload:** the client chunks and hashes the file, calls `StartUpload`, and gets back the list of chunks the server is missing plus a presigned PUT URL for each. It uploads those chunks straight to SeaweedFS, then calls `CommitUpload`. One Postgres transaction writes the version and a change-log row, then the server publishes the new `seq` to Valkey.
2. **Notify:** every API instance subscribed to that namespace's channel pushes the new `seq` down its open `WatchChanges` streams.
3. **Pull:** a notified device calls `ListChanges(cursor)`, receives the new versions with their chunk lists, and downloads only the chunks it does not already have, through presigned GET URLs.
4. **Public link:** `GET /s/{token}` is checked by the API, which streams the file by reading its chunks from SeaweedFS.

### Deployment shapes

- **Cloud VM (default demo):** everything in `docker-compose.prod.yml` on one VM; Caddy gets a certificate for your domain.
- **Home server (stretch):** the same stack at home, reached through a Nebula overlay network. A tiny public VM runs the Nebula lighthouse for discovery and NAT traversal; the SyncVault server issues each device's Nebula certificate at registration.
- **Observability:** Prometheus scrapes `/metrics` from the API and workers; Grafana ships with a committed dashboard.

## Repository layout and dev environment

One monorepo with a Go workspace: `server`, `client` and `sim` import the shared `pkg` module, so chunking, hashing, crypto and protocol types exist exactly once.

```
syncvault/
  go.work                    # Go workspace: server, client, pkg, sim
  Makefile                   # dev, test, lint, build, sim, bench targets
  CLAUDE.md                  # conventions for Claude Code (see Working agreement)
  .env.example
  pkg/                       # shared Go module
    chunker/                 # FastCDC + tests + fuzz tests
    hashing/
    proto/                   # ConnectRPC .proto files; generated Go + TS code
    merkle/                  # folder-tree Merkle hashing
    compress/                # zstd wrapper
    crypto/                  # E2EE helpers
    wasm/                    # builds chunker to WebAssembly for the web app
  server/
    cmd/server/main.go
    internal/
      config/  httpapi/  auth/  users/  devices/
      namespaces/  files/  versions/  chunks/  uploads/
      changelog/  realtime/  sharing/  links/  quota/
      gc/  storage/ (S3 API)  db/ (sqlc output)  metrics/
    migrations/              # goose SQL files
    queries/                 # sqlc .sql files
  client/
    cmd/syncvault/main.go    # CLI: login, start, status, pause, resume, logout
    internal/
      api/  localdb/  scanner/  watcher/  syncengine/  tray/  ignore/  overlay/ (Nebula, stretch)
  sim/                       # multi-client sync simulator (convergence test)
  web/                       # React + Vite app
  deploy/
    docker-compose.yml       # dev: postgres, seaweedfs, valkey, prometheus, grafana
    docker-compose.prod.yml  # prod: + server, web, caddy
    Caddyfile
    grafana/  prometheus/
  docs/
    architecture.md
    adr/                     # 0001-*.md decision records
    progress.md              # one entry per finished checkpoint
  .github/workflows/ci.yml
```

### Git and worktrees

1. Initialise the repo on `main` with the scaffold from checkpoint 0 and push it.
2. For each later checkpoint, create a worktree and branch next to the main checkout: `git worktree add ../syncvault-cp3 -b cp3-chunking`.
3. Work and test inside that worktree only.
4. When every acceptance criterion passes, merge to `main`, tag it `cp3`, and remove the worktree with `git worktree remove ../syncvault-cp3`.
5. Independent checkpoints may run in parallel worktrees; dependent ones wait for the merge.

### Local ports and commands

| Service | Port | Started by |
| --- | --- | --- |
| API server | 8080 | `make server` |
| Web app (Vite) | 5173 | `make web` |
| PostgreSQL | 5432 | `make dev` |
| SeaweedFS S3 API / master UI | 8333 / 9333 | `make dev` |
| Valkey | 6379 | `make dev` |
| Prometheus | 9090 | `make dev` |
| Grafana | 3000 | `make dev` |

Other targets: `make test` (all Go tests with `-race`), `make lint`, `make sim` (sync simulator), `make bench` (chunking and delta-sync benchmarks), `make build` (server, client for Windows/macOS/Linux, web).

## Data model

Everything a user sees lives in a namespace: each user has one root namespace, and every shared folder is its own namespace mounted into each member's tree. Changes, cursors, dedup and permissions are all scoped by namespace, which keeps sharing simple.

### PostgreSQL tables

All IDs are UUIDv7 from PostgreSQL 18's uuidv7() unless noted; every table has `created_at`.

| Table | Key columns | Notes |
| --- | --- | --- |
| `users` | `id`, `email` (unique, case-insensitive), `password_hash` (nullable: null for passkey-only accounts, ADR 0002), `display_name`, `root_namespace_id`, `quota_bytes` (default 5 GiB), `used_bytes` | `used_bytes` updated in the same transaction as chunk inserts and GC |
| `refresh_tokens` | `id`, `user_id`, `device_id`, `token_hash`, `family_id`, `expires_at`, `revoked_at` | Rotation with reuse detection: reuse of a rotated token revokes the whole family |
| `passkeys` | `id`, `user_id`, `credential_id` (unique), `public_key`, `sign_count`, `transports`, `aaguid`, `backup_eligible`, `backup_state`, `attestation_type`, `name`, `last_used_at` | WebAuthn credentials; backup flags are validated by go-webauthn on login (ADR 0002) |
| `webauthn_challenges` | `id`, `user_id` (nullable), `session` (jsonb), `expires_at` | In-flight passkey ceremony state; single use, 5-minute expiry, purged lazily (ADR 0002) |
| `devices` | `id`, `user_id`, `name`, `platform`, `client_version`, `last_seen_at`, `revoked_at` | One row per installed client or browser |
| `namespaces` | `id`, `kind` (`root` or `shared`), `owner_id`, `encrypted` (bool) |  |
| `namespace_members` | `namespace_id`, `user_id`, `role` (`owner`, `editor`, `viewer`), `mount_parent_id`, `mount_name` | Where a shared namespace appears in the member's root tree |
| `files` | `id`, `namespace_id`, `parent_id` (null at root), `name`, `is_dir`, `current_version`, `size`, `deleted_at`, `mount_namespace_id` (set on a mount: a folder that stands for a shared namespace, ADR 0008) | Unique (`namespace_id`, `parent_id`, lower(`name`)) where not deleted |
| `file_versions` | `id`, `file_id`, `version_no`, `size`, `content_hash`, `created_by_user`, `created_by_device`, `origin` (`upload`, `restore`, `conflict`) | Unique (`file_id`, `version_no`); `content_hash` = BLAKE3 of the ordered chunk hash list |
| `version_chunks` | `version_id`, `idx`, `chunk_hash`, `offset`, `length` | Primary key (`version_id`, `idx`) |
| `chunks` | `namespace_id`, `hash`, `size`, `stored_size`, `encoding` (`raw` or `zstd`), `storage_key`, `ref_count`, `last_referenced_at` | Primary key (`namespace_id`, `hash`); dedup happens per namespace; `stored_size` is what quotas count (ADR 0005) |
| `upload_sessions` | `id`, `namespace_id`, `user_id`, `device_id`, `file_id` (null for new files), `parent_id`, `name`, `base_version`, `chunk_list` (jsonb), `size`, `status`, `result` (jsonb), `expires_at` | Lets an interrupted upload resume; expires after 24 hours; `result` makes a repeated commit return the first answer (ADR 0005) |
| `idempotency_keys` | `user_id`, `key`, `procedure`, `response`, `created_at` | Primary key (`user_id`, `key`); stored response of a mutating RPC, kept 24 hours (ADR 0005) |
| `change_log` | `seq` (bigserial), `namespace_id`, `file_id`, `action` (`create`, `update`, `move`, `delete`, `restore`), `version_no`, `actor_device_id`, `at` | Append-only; devices sync from it |
| `device_cursors` | `device_id`, `namespace_id`, `last_seq` | Where each device has read up to |
| `public_links` | `id`, `token_hash`, `file_id`, `created_by`, `password_hash` (nullable), `expires_at`, `max_downloads`, `download_count`, `revoked_at` | Token itself is shown once and never stored in plain text |
| `user_keys` | `user_id`, `public_key`, `encrypted_private_key`, `kdf_salt`, `kdf_params`, `recovery_encrypted_private_key` | E2EE checkpoint only (migration 00020) |
| `namespace_keys` | `namespace_id`, `user_id`, `epoch`, `wrapped_key` | E2EE: one sealed copy of each key epoch's vault key per member (migration 00021, ADR 0012); `namespaces.key_epoch` is the current epoch |

### Object storage layout (SeaweedFS, S3 API)

- Bucket `syncvault-chunks`, object key `{namespace_id}/{hash[0:2]}/{hash}` where `hash` is the BLAKE3 hex of the plaintext chunk (or its keyed hash in encrypted namespaces).
- Objects are stored zstd-compressed when that saves at least 5%; a `x-amz-meta-enc` header records `zstd` or `raw`.
- Uploads carry a transport checksum (`Content-MD5` or the strongest `x-amz-checksum-*` the store supports) so corrupted transfers are rejected.
- A background scrubber re-reads a sample of chunks each day and verifies their BLAKE3 hash.
- Code talks only to the S3 API through one `storage.Blob` interface, so SeaweedFS, Garage or a cloud S3 bucket are interchangeable by config.

### Valkey keys

| Key | Type | Use |
| --- | --- | --- |
| `ns:{namespace_id}:changed` | pub/sub channel | Payload = latest `seq`; every server instance forwards it to open `WatchChanges` streams |
| `rl:{scope}:{id}:{route}` | counter with TTL | Rate limiting; a fixed window (`INCR` + `EXPIRE`) in v1 (ADR 0004) |
| `presence:device:{device_id}` | string with 60 s TTL | Online presence, refreshed by stream heartbeats |
| `merkle:{namespace_id}` | hash | Cached folder hashes; invalidated on commit |

## Sync protocol and core algorithms

The server is the single source of truth: every file has a version number that only goes up, devices learn about changes from a per-namespace change log, and a commit is accepted only if it was built on the current version. Anything else becomes a conflicted copy, never an overwrite.

### Chunking (FastCDC)

- Parameters: minimum 256 KiB, average 1 MiB, maximum 4 MiB, normalisation level 2. The gear table is generated once from a fixed seed and committed, so every platform cuts identical boundaries.
- Files smaller than 256 KiB are a single chunk.
- Chunk ID = BLAKE3 hex of the plaintext chunk. In encrypted namespaces it is BLAKE3 keyed with the namespace key, so the server never learns plaintext hashes.
- Required tests: same input gives the same chunks; reassembled chunks equal the original; inserting bytes in the middle of a 100 MiB file changes at most 3 chunks (property test plus fuzz test).

### Upload and commit

1. The client chunks and hashes the file, then calls `StartUpload` with the namespace, parent folder, name or file ID, `base_version`, total size and the ordered list of chunk hashes and sizes.
2. The server checks permission, quota and the file name, creates an `upload_session`, and returns the hashes it does not already store in that namespace, each with a presigned PUT URL valid for 15 minutes.
3. The client zstd-compresses each missing chunk when that helps, uploads it straight to SeaweedFS with retries and exponential backoff, and can call `GetUploadSession` after a crash to see what is still missing.
4. The client calls `CommitUpload`. The server confirms every chunk exists, then in one transaction: locks the file row (`SELECT … FOR UPDATE`), compares `current_version` with `base_version`, inserts the version and its chunk list, increments chunk `ref_count`s, updates `used_bytes`, and appends a `change_log` row.
5. After the commit, the server publishes the new `seq` to Valkey. Committing the same session twice returns the first result (idempotent).

### Conflict rules

| Situation | Result |
| --- | --- |
| Edit committed on an old `base_version` | Saved as `name (conflicted copy from <device> <YYYY-MM-DD HHmm>).ext` next to the original; both sides keep their work |
| Edit on a file that was deleted elsewhere | The edit wins: the file is restored with the new version |
| Two moves or renames of the same file | Last commit wins on the path; content is never lost |
| Folder moves that would form a cycle (A into B on one device, B into A on another) | The first to reach the server wins; the other is dropped with `MOVE_CYCLE` and its device puts the folder back, keeping edits inside |
| New file whose name is already taken | Saved as a conflicted copy |
| Folder deleted while it holds unsynced edits | The edited files survive and the folder is recreated around them |
| Local file changed while a newer server version arrives | The local file becomes a conflicted copy and is uploaded, then the server version is written |

### Pull: change log and cursor

- Each device stores `last_seq` per namespace and calls `ListChanges(namespace, since_seq, limit 1000)`, which returns entries in `seq` order plus `has_more`.
- The client applies only the final state per file ID in a batch, so 50 quick saves of one file cost one download.
- Downloads go to `.syncvault/tmp`, each chunk's BLAKE3 is verified, the whole file's `content_hash` is checked, then the file is fsynced and atomically renamed into place.
- Change-log rows older than 90 days are compacted. A cursor older than that gets `CURSOR_EXPIRED`, and the client falls back to a Merkle resync.

### Merkle tree resync (anti-entropy)

- Folder hash = BLAKE3 of the sorted list of (name, is\_dir, child folder hash or file `content_hash`). The root hash per namespace is cached in Valkey and recomputed lazily after commits.
- `GetTreeHash(namespace, folder_id)` returns a folder's hash and its children's hashes. The client compares with its local tree and descends only into folders that differ.
- Used on first start, after `CURSOR_EXPIRED`, and every 6 hours as a safety net that catches any bug in incremental sync.

### Renames and moves

- If the watcher sees a delete and a create with the same content hash within 2 seconds in one namespace, the client sends `Move` instead of re-uploading.
- `Move(file_id, new_parent_id, new_name, base_version, new_namespace_id)` appends a `move` change (`new_namespace_id` picks the top of another namespace when `new_parent_id` is empty, ADR 0008). Moving into another namespace (such as a shared folder) copies chunk objects server-side with S3 `CopyObject` when the target lacks them, creates the file there, then deletes the source.

### Deletes, trash and versions

- Delete sets `deleted_at`; trash keeps files for 30 days.
- Restoring an old version creates a new version (`origin = restore`) pointing at the old chunk list; no bytes are copied.
- Retention: every version for 30 days, then the last 50 versions per file.

### Chunk garbage collection

- `ref_count` changes in the same transaction as versions. A chunk with `ref_count = 0` for more than 24 hours is deleted from storage, then from the table; the grace period protects uploads still in flight.
- A weekly mark-and-sweep recounts references from `version_chunks`, repairs any drift, and reports it as a metric.
- Objects in the bucket with no table row (abandoned uploads) are deleted after 48 hours.
- Reusing an unreferenced chunk (`StartUpload` finding it already stored) restarts its grace period, and one advisory lock lets a single server instance run GC at a time (ADR 0009).

### Limits and names

- Maximum file size 50 GiB.
- Names are Unicode NFC-normalised, at most 255 bytes, and may not contain `/` or NUL or be `.` or `..`.
- Names are unique case-insensitively within a folder, so Windows and macOS clients never clash.

## API specification

The API is a set of ConnectRPC services in `pkg/proto/syncvault/v1/*.proto`, generated with `buf` into Go handlers and a TypeScript client. Browsers call them as HTTP POST with JSON; the desktop client uses binary Protobuf. Only public links, health checks and metrics are plain HTTP routes.

### Services

| Service | RPCs | Notes |
| --- | --- | --- |
| `AuthService` | `Register`, `Login`, `BeginPasskeyRegistration`, `FinishPasskeyRegistration`, `BeginPasskeyLogin`, `FinishPasskeyLogin`, `Refresh`, `Logout` | Password login stays as a fallback; `Refresh` rotates the refresh token |
| `DeviceService` | `RegisterDevice`, `ListDevices`, `RenameDevice`, `RevokeDevice` | Revoking a device kills its refresh tokens and open streams |
| `FileService` | `ListFolder`, `Stat`, `CreateFolder`, `Move`, `Delete`, `ListTrash`, `RestoreFromTrash`, `ListVersions`, `RestoreVersion`, `GetDownloadPlan`, `SearchByName` | `GetDownloadPlan` returns the chunk list with presigned GET URLs |
| `UploadService` | `StartUpload`, `GetUploadSession`, `CommitUpload`, `AbortUpload` | See Upload and commit |
| `SyncService` | `ListChanges`, `WatchChanges` (server stream), `GetTreeHash` | `WatchChanges` sends `{namespace_id, seq}` events plus a heartbeat every 25 s |
| `ShareService` | `ShareFolder`, `ListMembers`, `UpdateMemberRole`, `RemoveMember`, `ListSharedWithMe`, `LeaveShare` | Owner-only actions are checked server-side |
| `LinkService` | `CreateLink`, `ListLinks`, `RevokeLink` | The token is returned once, at creation |
| `AccountService` | `GetUsage`, `UpdateProfile`, `DeleteAccount` | `GetUsage` returns used and quota bytes |
| `KeyService` (E2EE) | `SetupKeys`, `GetMyKeys`, `ChangePassphrase`, `GetPublicKey`, `CreateVault`, `PutNamespaceKeys`, `GetNamespaceKey`, `RotateNamespaceKey`, `ListVaultMembers` | Server stores only public keys and wrapped secrets; rotation per ADR 0012 |
| `SearchService` (stretch) | `SemanticSearch` | pgvector similarity over file embeddings |

### Plain HTTP routes

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/s/{token}` | Public link page; streams the file or lists a shared folder |
| POST | `/s/{token}/unlock` | Password check for protected links; sets a short-lived cookie |
| GET | `/healthz`, `/readyz` | Liveness, and readiness (Postgres, Valkey, storage reachable) |
| GET | `/metrics` | Prometheus metrics, internal network only |

### Conventions

- Auth: `Authorization: Bearer <access JWT>`; the JWT carries `user_id` and `device_id`. Access tokens live 15 minutes, refresh tokens 30 days.
- Sessions: every session is bound to a device row; web sessions receive the refresh token only as an HttpOnly cookie, never in the response body ([ADR 0003](adr/0003-device-bound-sessions.md)).
- Errors use Connect codes with a machine-readable reason in the error details: `VERSION_CONFLICT` (failed\_precondition), `QUOTA_EXCEEDED` and `RATE_LIMITED` (resource\_exhausted), `CURSOR_EXPIRED` (out\_of\_range), `NAME_INVALID` and `NAME_TAKEN` (invalid\_argument, already\_exists), `MOVE_CYCLE` (failed\_precondition: a `Move` that would put a folder inside itself), plus the standard unauthenticated, permission\_denied and not\_found.
- Rate limits: login 5 per minute per IP and email; `StartUpload` 120 per minute per device; public-link downloads 30 per minute per IP.
- Every mutating RPC accepts an `idempotency_key`; retries with the same key return the original result.
- Breaking changes go in a new package version (`syncvault.v2`); `buf breaking` runs in CI.

## Desktop sync client

The client is one Go binary, `syncvault`, that runs as a background daemon with a tray icon and keeps `~/SyncVault` identical to the user's root namespace, including mounted shared folders. It builds for Windows, macOS and Linux from the same code.

### CLI

| Command | Does |
| --- | --- |
| `syncvault login --server <url>` | Logs in (opens the browser for passkey login), registers the device, stores tokens in the OS keychain |
| `syncvault start` | Starts the daemon and tray icon; `--headless` skips the tray |
| `syncvault status` | Shows state, queue size, last sync time and any errors |
| `syncvault pause` / `resume` | Stops or restarts syncing |
| `syncvault conflicts` | Lists conflicted copies |
| `syncvault logout` | Revokes the device and removes local credentials; files stay on disk |

### Behaviour

- **Local state:** SQLite at `~/.syncvault/state.db` with, per path: file ID, namespace, synced version, size, mtime, content hash and chunk list; plus cursors per namespace.
- **Startup:** walk the folder, compare against the state DB (size and mtime first, re-hash only when those differ), then run a Merkle resync with the server.
- **Watching:** `syncthing/notify (native recursive watching: FSEvents on macOS, inotify on Linux, ReadDirectoryChangesW on Windows)` events are debounced per path for 500 ms, and a file is uploaded only after its size and mtime stay unchanged for 1 second, so half-written files are not sent. A full rescan runs every hour as a safety net, because every OS watcher can miss events.
- **Ignored by default:** `.DS_Store`, `Thumbs.db`, `desktop.ini`, `~$*`, `*.swp`, `*.tmp`, `.~lock.*#`, `.syncvault/`; users add patterns in `.syncvaultignore` (gitignore syntax).
- **Queues:** at most 4 parallel chunk uploads and 4 downloads; uploads resume from `upload_sessions` after a crash or reboot.
- **Remote changes:** a `WatchChanges` stream triggers `ListChanges`; if the stream drops, reconnect with backoff and poll every 60 seconds meanwhile.
- **Writes:** remote files are written through `.syncvault/tmp` and an atomic rename; the client's own writes are tagged so the watcher does not echo them back as uploads.
- **Permissions:** viewer-role shared folders are made read-only on disk; local edits there become conflicted copies in the user's root.
- **Logs:** JSON logs rotated at 10 MB under `~/.syncvault/logs`.

### Tray icon

- States: synced (check), syncing (arrows plus a count), paused, offline, error.
- Menu: Open SyncVault folder, Open web app, Recent changes (last 10), Pause or Resume, Settings (launch at login, bandwidth limit), Quit.
- A desktop notification appears when a conflicted copy is created.

### Stretch features

- **QUIC transport:** chunk transfers over HTTP/3 with `quic-go` when the server supports it, with automatic fallback to HTTP/2.
- **Nebula overlay:** the client fetches its Nebula certificate at registration and joins the overlay, so a home server is reachable from anywhere without open ports.
- **Move CRDT:** offline folder moves on two devices merge without cycles or lost files, following Kleppmann et al.'s replicated-tree move algorithm. The server's commit order is the move order; a `Move` that would put a folder inside its own subtree fails with `MOVE_CYCLE` and the losing device puts the folder back (ADR 0013).

## Web app (PWA)

The web app is the phone experience and the admin view on a laptop: browse, upload, share, restore and manage devices. It uses the same chunker as the desktop client (compiled to WebAssembly), so a file uploaded from the browser deduplicates against the same file uploaded from a laptop.

### Pages

| Page | Contents |
| --- | --- |
| Sign up / Log in | Passkey first, password fallback; "add a passkey" prompt after password login |
| Files | Breadcrumbs, list and grid views, sort, multi-select, drag-and-drop upload, new folder, rename, move, delete; live updates from `WatchChanges` |
| File preview | Images, PDF, text and code, audio and video inline; download button |
| Version history | Side panel per file: version, size, device, time; restore any version |
| Trash | Deleted items with days left; restore or delete forever |
| Shared with me | Folders others shared, with role badges; leave share |
| Share dialog | Invite by email with viewer or editor role; member list; public link with expiry, password and download limit |
| Devices | Each device with platform and last seen; rename or revoke |
| Settings | Profile, passkeys, storage bar (used of quota), dedup and compression savings, encryption setup |
| Public link page | No login; file preview and download, or a folder listing; password prompt when set |

### Behaviour

- Hashing and chunking run in a Web Worker so the page stays responsive; uploads run 4 chunks in parallel with a progress bar per file and an overall one.
- Uploads survive a page reload by resuming the `upload_session` saved in IndexedDB.
- Responsive from 360 px wide; bottom navigation on phones; installable as a PWA with an app icon and splash screen.
- Light and dark themes following the system setting.
- Accessibility: keyboard navigation for the file list, visible focus, labels on icon buttons.
- Stretch: "Available offline" toggle per file or folder stores copies in the Origin Private File System, kept current by the change stream.

## Multi-user, sharing and security

Every request is authorised against namespace membership before it touches data, and every storage key starts with the namespace ID, so one user can never read another's files by guessing an ID.

### Users and quotas

- Each user gets a root namespace at sign-up and a default quota of 5 GiB.
- `used_bytes` counts the stored size of unique chunks in namespaces the user owns; shared folders count against their owner.
- A commit that would exceed the quota fails with `QUOTA_EXCEEDED` before any version is written.

### Sharing

1. The owner shares a folder. In one transaction the folder's subtree moves into a new `shared` namespace, and a mount entry keeps it at the same path in the owner's tree.
2. Each invited user gets a `namespace_members` row (viewer or editor) and a mount at the top of their root, named after the folder; a name clash adds a suffix such as `Photos (from Asha)`.
3. Editors can create, edit, move and delete inside the folder; viewers can read and download. Only the owner can invite, change roles or unshare.
4. Removing a member deletes their mount; their devices remove the local copy on the next sync.

### Public links

- 32-byte random token, base64url, shown once; only its hash is stored.
- Optional password (argon2id), expiry date and maximum downloads; revocable at any time.
- Downloads are rate-limited and counted; expired or revoked links return 404 with no detail.

### Security baseline

- Passwords hashed with argon2id; passkeys through WebAuthn with user verification required.
- Refresh-token rotation with reuse detection: reusing an old token revokes that whole token family.
- HTTPS everywhere through Caddy; HSTS on; secure, HttpOnly cookies for the web refresh token.
- Presigned URLs expire in 15 minutes and are scoped to one object key.
- Strict input validation on every RPC; SQL only through sqlc-generated queries.
- CORS limited to the web app's origin; security headers (CSP, frame-ancestors) on all pages.
- Secrets only in environment variables; `.env.example` committed, real `.env` ignored.
- `govulncheck` and `npm audit` run in CI.

### End-to-end encryption (opt-in vaults)

A vault is a namespace marked `encrypted`: the server stores only ciphertext and never sees file contents, chunk hashes of plaintext, or (stretch) file names.

1. **Keys:** each user has an X25519 key pair. The private key is encrypted with a key derived from the user's passphrase through Argon2id and stored on the server, so any of their devices can unlock it.
2. **Vault key:** each vault has a random 256-bit key per key epoch, sealed to every member's public key and stored in `namespace_keys`. Rotation (on member removal or on demand, by an owner or editor's client) starts a new epoch with a new key sealed to every current member; the server rejects uploads under an older epoch, and refuses uploads altogether after a member leaves or is removed until a member's client has rotated (clients do it by themselves), and old content stays readable by members who keep the old keys (lazy rotation, ADR 0012).
3. **Chunks:** each chunk is encrypted with XChaCha20-Poly1305 under the vault key with a synthetic nonce (a keyed BLAKE3 of the chunk ID, so re-encoding a chunk gives the same bytes; ADR 0010). Vault chunks are stored raw, never compressed, at plaintext size + 40 bytes. Its ID is BLAKE3 keyed with the vault key, so dedup still works inside the vault without revealing plaintext hashes.
4. **Sharing a vault:** the owner's client seals the vault key to the new member's public key; the server never handles the plain key.
5. **Recovery:** a recovery key is shown once at setup. Losing both the passphrase and the recovery key means the data cannot be recovered, and the UI says so plainly.
6. **Trade-off to document in an ADR:** vault chunks never deduplicate across vaults or users, which is the price of the server learning nothing (ADR 0010).
7. **Refusals:** public links on a vault, and moves between a vault and another namespace, are refused; a member who already held a key can still decrypt content from before their removal (rotation protects content added afterwards).

## Quality targets, testing and observability

Correctness comes before speed: the deterministic simulator must pass before any performance work, and every number in the README comes from a script in `make bench`.

### Targets

| Area | Target |
| --- | --- |
| Sync latency, small file, both devices online | Under 5 s end to end |
| Delta sync | Editing 1 MiB inside a 500 MiB file uploads under 5 MiB |
| Metadata RPCs | p95 under 100 ms at 200 requests/s on a 2 vCPU VM |
| Chunking throughput | At least 500 MiB/s per core for FastCDC + BLAKE3 |
| Client at idle | Under 1% CPU and 80 MB RAM with 100,000 files watched |
| Durability | A crash at any point never leaves a partial version or loses committed data |

### Test layers

| Layer | Tool | Must cover |
| --- | --- | --- |
| Unit | `go test` | Chunker, Merkle hashing, conflict rules, name validation, token rotation |
| Property and fuzz | `testing/quick`, `go test -fuzz` | Chunk reassembly, boundary stability after inserts, protobuf decoding, golden test vectors shared by the Go and WASM chunkers |
| Integration | testcontainers-go (Postgres, Valkey, SeaweedFS) | Upload/commit/pull, sharing permissions, quota, GC with real storage |
| End to end | Playwright | Sign up, upload, share, public link, restore version, on desktop and phone viewports |
| Load | k6 | Metadata RPC p95 and upload throughput at target load |
| Deterministic simulation | `sim/` | Built on testing/synctest; see below |

### Deterministic simulation testing

The simulator runs the real sync engine and server logic inside one process, with the clock, network, disk and randomness replaced by fakes driven from a single seed. It runs inside testing/synctest bubbles (Go 1.25+) for a fake clock, uses in-memory net.Pipe connections instead of real sockets, and drives the sync engine as an explicit step-by-step state machine so goroutine scheduling cannot change the outcome.

- Each run starts 3 to 5 simulated devices that randomly create, edit, rename, move and delete files, go offline and come back.
- Faults injected: dropped and delayed messages, server restarts mid-commit, client crashes mid-download, full disks, clock skew between devices.
- After the run, every device is brought online until quiet. Invariants checked: all devices hold identical trees; every committed version is still readable; every byte any device ever wrote exists as a file or a conflicted copy; chunk `ref_count`s match `version_chunks`.
- A failure prints its seed, and `make sim SEED=<n>` replays it exactly.
- CI runs 1,000 seeds per pull request; a nightly job runs 100,000.

### Observability

- Metrics: RPC latency histograms by method, bytes uploaded and downloaded, dedup ratio, compression ratio, chunks stored, GC deletions, open `WatchChanges` streams, commit conflicts, quota rejections.
- A Grafana dashboard JSON lives in `deploy/grafana/` and loads automatically.
- Logs: JSON with `request_id`, `user_id` and `device_id` on every line; no file names or contents in logs.

### Code quality

- `golangci-lint`, ESLint and Prettier must pass; `go test -race` in CI.
- Conventional Commits; one ADR in `docs/adr/` for every significant decision.
- README sections: what it is, a demo GIF, architecture diagram, how to run, benchmarks with real numbers, and a design decisions summary.

## Checkpoints

Build in this order. A checkpoint is done only when every box below it is ticked, CI is green, `docs/progress.md` has an entry, and the branch is merged and tagged. Checkpoints 0 to 11 are the core product; S1 to S8 are optional stretch work, each independent of the others.

### CP0 — Scaffold and dev environment

- [ ] Monorepo layout from this doc, Go workspace, `buf` config, Vite app, `CLAUDE.md`
- [ ] `make dev` starts Postgres, SeaweedFS, Valkey, Prometheus and Grafana; `make server` and `make web` run with hot reload
- [ ] CI runs lint, tests and builds on every push
- [ ] `/healthz` and `/readyz` respond; first ADR records the stack choices

### CP1 — Accounts, sessions and devices

- [ ] Register and log in with password; JWT access and rotating refresh tokens with reuse detection
- [ ] Passkey registration and login work in Chrome and Safari
- [ ] Device registration, list, rename and revoke; revoking kills that device's tokens
- [ ] Root namespace created at sign-up; web sign-up and login pages done

### CP2 — Basic cloud drive

- [ ] Create folders, list, rename, move and delete through `FileService`
- [ ] Upload and download whole files (one chunk each) through presigned URLs
- [ ] Web file browser with breadcrumbs, drag-and-drop upload and download
- [ ] Name validation and case-insensitive uniqueness enforced and tested

### CP3 — Chunking, dedup and compression

- [ ] FastCDC + BLAKE3 in `pkg/chunker` with property and fuzz tests passing
- [ ] Full `StartUpload` / `CommitUpload` flow; only missing chunks are uploaded
- [ ] zstd per chunk when it saves at least 5%
- [ ] Resumable uploads after a killed client or reloaded page
- [ ] Chunker compiled to WASM with TinyGo and used by the web app; golden test vectors pass in both Go and WASM in CI
- [ ] Benchmark recorded: bytes uploaded for a 1 MiB edit inside a 500 MiB file

### CP4 — Versions and trash

- [ ] Every commit creates a version; history panel in the web app
- [ ] Restore any version without copying bytes
- [ ] Trash with 30-day retention and restore; retention policy enforced by a job

### CP5 — Change log and realtime

- [ ] `change_log` written in the commit transaction; `ListChanges` with cursors and paging
- [ ] `WatchChanges` stream fans out across 2 server instances through Valkey
- [ ] Merkle folder hashes and `GetTreeHash`, tested against a brute-force comparison
- [ ] The web app updates live when another tab changes a file

### CP6 — Desktop sync client

- [ ] `login`, `start`, `status`, `pause`, `resume`, `logout` commands
- [ ] Initial scan, watcher with debounce and ignore rules, upload and download queues
- [ ] Atomic writes; no echo uploads of the client's own writes
- [ ] Tray icon with states and menu on Windows, macOS and Linux
- [ ] Demo: a file saved on one laptop appears on a second machine in under 5 seconds

### CP7 — Conflicts, moves and the deterministic simulator

- [ ] Every row of the conflict rules table implemented with a test
- [ ] Rename and move detection sends `Move` instead of re-uploading
- [ ] `sim/` runs real engine code inside testing/synctest with fake clock, network and disk; seeds replay exactly
- [ ] 10,000 seeds pass with all invariants holding; 1,000 seeds run in CI

### CP8 — Sharing, public links and quotas

- [ ] Share a folder with viewer or editor roles; mounts appear for members on web and desktop
- [ ] Viewer folders are read-only on disk; permission tests for every RPC
- [ ] Public links with password, expiry, download limit and revoke
- [ ] Quotas enforced and shown in the storage bar

### CP9 — Garbage collection, observability and performance

- [ ] Chunk GC with a 24-hour grace period, weekly mark-and-sweep, orphan cleanup, scrubber
- [ ] Prometheus metrics and the Grafana dashboard
- [ ] k6 load test meets the metadata p95 target
- [ ] `make bench` produces the README numbers: delta sync, dedup ratio, compression ratio, chunking throughput

### CP10 — Cloud deployment and live demo

- [ ] `docker-compose.prod.yml` with Caddy and HTTPS on a real domain, on one VM
- [ ] Nightly Postgres backup and a tested restore
- [ ] Desktop client release binaries for 3 platforms attached to a GitHub release
- [ ] README with demo GIF, architecture diagram, benchmarks and the live link

### CP11 — End-to-end encrypted vaults

- [x] Key setup with passphrase and recovery key on web and desktop
- [x] Encrypted chunks with keyed chunk IDs; dedup works inside a vault
- [x] Sharing a vault seals its key to the new member; the simulator covers vaults
- [x] A test proves the server database and bucket contain no plaintext from a vault
- [x] ADR on the encryption design and its dedup trade-off

### Stretch checkpoints

- [ ] **S1 — QUIC transport:** chunk transfers over HTTP/3 with `quic-go`, fallback to HTTP/2, and a benchmark on a lossy network
- [ ] **S2 — Nebula private network:** the server issues Nebula certificates at device registration; a lighthouse on a small VM; a home server reachable with no open ports
- [ ] **S3 — Offline web:** "Available offline" folders stored in OPFS and kept current
- [x] **S4 — Move CRDT:** concurrent offline moves converge without cycles; simulator scenarios added
- [ ] **S5 — Erasure coding:** Reed-Solomon (`klauspost/reedsolomon`) splits chunks across 3 independent S3 backends; any one can be lost without data loss
- [ ] **S6 — Semantic search:** text extracted from documents, embedded with a local open model, searched with pgvector
- [ ] **S7 — Flutter app:** Android and iOS app with browsing, upload, camera-roll backup and offline files
- [ ] **S8 — Rust/WASM chunker:** rewrite FastCDC + BLAKE3 in Rust (`wasm-bindgen`), pass the same golden test vectors, swap it into the web app, and publish a Go-vs-Rust WASM benchmark (size, throughput) in the README

## Working agreement for Claude Code

Claude Code builds one checkpoint at a time, in its own git worktree, and stops for review at the end of each one.

### Rules

1. Read this whole doc before writing code. In CP0, save it in the repo as `docs/requirements.md` and write `CLAUDE.md` with the conventions below.
2. Work in a worktree and branch per checkpoint (`../syncvault-cpN`, branch `cpN-<slug>`). Never commit directly to `main`.
3. Write tests with the code, not after it. A checkpoint is not done until its acceptance boxes pass and `make test lint` is green.
4. Shared logic (chunking, hashing, Merkle, protocol types, crypto) lives only in `pkg/`; never duplicate it in `server/` or `client/`.
5. Do not change the data model, the sync protocol or the API contract without proposing it first; once agreed, record it as an ADR in `docs/adr/` and update `docs/requirements.md`.
6. Small commits using Conventional Commits (`feat(sync): …`, `fix(client): …`).
7. No secrets in the repo; add every new setting to `.env.example` with a comment.
8. Prefer the standard library and the libraries named in this doc; ask before adding any new dependency, and only add open-source ones.
9. At the end of each checkpoint: append a short entry to `docs/progress.md` (what was built, decisions, known gaps, benchmark numbers), update the README, merge, tag `cpN`, and remove the worktree.
10. When something is ambiguous, pick the simplest option that keeps the invariants in the sync protocol section true, and write the choice down in `docs/progress.md`.

### Starter prompt

Paste this into Claude Code in an empty folder, with this doc saved there as `requirements.md`:

```
Read requirements.md fully. It is the spec for SyncVault, a multi-user
file sync service in Go + React. Follow its "Working agreement for
Claude Code" exactly.

Start with CP0: initialise the git repo on main, create the monorepo
layout, Go workspace, buf config, Vite app, Makefile, Docker Compose
dev stack (Postgres, SeaweedFS, Valkey, Prometheus, Grafana), CI
workflow, CLAUDE.md, docs/requirements.md and the first ADR.

When every CP0 acceptance box passes, stop and show me a summary.
Then create a worktree for CP1 and wait for my go-ahead.
```
