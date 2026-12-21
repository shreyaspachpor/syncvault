# Progress

One entry per finished checkpoint.

## CP0: Scaffold and dev environment (2026-12-06)

**Built**

- Go workspace with modules `pkg`, `server`, `client`, `sim`; the client CLI is a stub.
- buf config. `errors.proto` defines the spec's machine-readable error reasons (`ErrorReason`, `ErrorDetail`), with generated Go (`pkg/proto/gen`) and TS (`web/src/gen`).
- API server with `/healthz` (liveness) and `/readyz` (Postgres, Valkey and S3 reachable), JSON slog logs with request IDs, graceful shutdown.
- Dev stack in `deploy/docker-compose.yml`: Postgres 18, SeaweedFS, Valkey, Prometheus, Grafana (Prometheus datasource provisioned).
- Vite + React + TS + Tailwind app with ESLint and Prettier.
- Makefile (`dev`, `server`, `web`, `test`, `lint`, `proto`, `build`, `sim`, `bench`), CI workflow (Go, web and proto jobs), `CLAUDE.md`, ADR 0001.

**Decisions** (see ADR 0001)

- TypeScript pinned to 6.0 for typescript-eslint compatibility; the template's oxlint replaced with ESLint + Prettier.
- Go hot reload via air as a dev-only `go tool`.
- Valkey readiness via a raw RESP `PING`; the client library choice is deferred to CP5.
- Generated TS lives in `web/src/gen` rather than `pkg/proto`.
- `docs/requirements.md` is the spec; the copy at the repo root was moved there.
- `erasableSyntaxOnly` removed from `web/tsconfig.app.json`: protoc-gen-es emits TS `enum`s, which that flag rejects.
- The dev Postgres host port is `POSTGRES_PORT` (default 5432), so a machine that already runs Postgres on 5432 can move the container without editing the compose file.

**Known gaps**

- Internal package directories from the layout (`server/internal/auth`, `client/internal/scanner`, …) are created by the checkpoint that fills them, not as empty placeholders.
- `/metrics` arrives in CP9, so Prometheus's `api` scrape target shows as down until then.
- Migrations (goose), sqlc and the first tables arrive in CP1.
- `make sim` and `make bench` run real commands but have nothing to run until CP7 and CP3.

**Benchmarks:** n/a

## CP1: Accounts, sessions and devices (2026-12-07)

**Built**

- `AuthService` and `DeviceService` (ConnectRPC): password sign-up/login (argon2id), passkey sign-up/login and "add a passkey" (go-webauthn; resident keys and user verification required), refresh-token rotation with family reuse detection, logout, device register/list/rename/revoke.
- Schema via goose (`server/migrations/00001_accounts.sql`, run on startup) and sqlc (`server/queries`, `server/internal/db`): users, namespaces, namespace_members, devices, refresh_tokens, passkeys, webauthn_challenges. Sign-up creates the user, root namespace, owner membership, device and session in one transaction.
- Every request re-checks the device, so revocation takes effect at once. Login is rate-limited to 5/min per IP and per email in Valkey (configurable via `LOGIN_RATE_LIMIT_PER_MINUTE`).
- Web: sign-up (passkey first, password fallback), login, "Add a passkey" prompt, devices page; access token in memory, refresh token in an HttpOnly cookie, refreshes serialised across tabs with the Web Locks API.
- Tests: unit tests (passwords, JWT, validation), 8 testcontainers integration tests (Postgres 18 + Valkey), 7 Playwright scenarios × desktop and phone (14 runs) including passkeys through Chromium's virtual authenticator and a two-tab refresh race. CI gains an e2e job and an sqlc drift check.

**Decisions** (ADRs 0002–0004; all approved by the user before implementation)

- New tables `passkeys` and `webauthn_challenges`; `users.password_hash` nullable for passkey-only accounts.
- Sessions bound to device rows; web refresh token only as cookie `sv_refresh`.
- golang-jwt/jwt/v5 for JWTs; valkey-go adopted in CP1 (earlier than planned) for the login rate limit, replacing CP0's raw PING.
- `BeginPasskeyLogin` always returns username-less (discoverable) options, so it never reveals whether an email has an account.
- Login fails closed (Unavailable) when Valkey is unreachable; the email part of the rate-limit key is hashed.
- `idempotency_key` is not on auth/device RPCs (naturally idempotent or session-issuing); it arrives with FileService/UploadService in CP2.
- `server/go.mod` uses `replace => ../pkg` so `go mod tidy` works without fetching the private repo.

**Known gaps**

- Safari passkeys are untested (no macOS here); the user will test on macOS. Chromium is covered by e2e.
- The client IP for rate limiting is the socket peer; trusting `X-Forwarded-For` from Caddy comes in CP10.
- A refresh with a revoked device's token is logged as "reuse detected" (the table has no revocation reason). The response (401) is correct.
- Request logs show the Connect route as `/syncvault.v1.AuthService/*` rather than the procedure name; per-method metrics come in CP9.
- Expired challenges and refresh tokens are purged lazily; a cleanup worker comes with the background workers in CP9.
- On Windows, testcontainers needs `TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=//var/run/docker.sock` (see `.env.example`).

**Benchmarks:** n/a

## CP2: Basic cloud drive (2026-12-07)

**Built**

- `FileService` (ListFolder with breadcrumbs, Stat, CreateFolder, Move, Delete, GetDownloadPlan) and `UploadService` (StartUpload, GetUploadSession, CommitUpload, AbortUpload) over migration `00002_files.sql`.
- Chunk bytes go straight between the browser and SeaweedFS through 15-minute presigned URLs, signed for the web origin and proxied same-origin (no CORS). Each PUT carries a signed `x-amz-checksum-sha256`; SeaweedFS rejects corrupted bodies.
- Commit runs in one transaction (file row lock, base-version check, version + chunk list, ref counts, `used_bytes`), is idempotent per session, and saves conflicted copies for a stale base version or a taken name.
- Names: NFC, ≤255 bytes, no `/`/NUL/`.`/`..`, unique case-insensitively per folder (`NAME_INVALID`, `NAME_TAKEN`). Every RPC checks namespace membership; viewers can't write.
- Web file browser: breadcrumbs, list/grid, sort, multi-select with keyboard support, new folder, rename, move dialog, delete, drag-and-drop upload with progress and cancel, download with per-chunk BLAKE3 verification.
- Tests: name/conflict-name unit tests; 5 integration tests on Postgres + Valkey + SeaweedFS (folder ops, idempotency, upload/download/dedup/conflicts/empty files, corrupt PUT + resume, cross-user and viewer permissions); Playwright 20/20 on desktop and phone.

**Decisions for your review** (ADR 0005, made autonomously overnight)

- CP2 uses the real chunked upload protocol and the CP3 WASM chunker (branch `cp3-chunking` merged in early) rather than throwaway one-chunk code. CP3 adds zstd, resume-after-reload, and the benchmark.
- New table `idempotency_keys` (24 h) and extra columns `chunks.stored_size`/`encoding`, `upload_sessions.size`/`result`; spec updated.
- New dependency `golang.org/x/text` for NFC normalisation.
- Contract additions before implementation: empty `namespace_id` means the caller's root namespace; `ChunkRef.checksum_sha256`.
- Editing a file deleted elsewhere returns FailedPrecondition until CP7 implements "the edit wins".

**Known gaps**

- Quota is tracked (`used_bytes`) but enforced only in CP8; `change_log` rows arrive in CP5.
- Downloads assemble the whole file in memory (fine for now; streaming to disk later).
- Folder drag-and-drop upload shows a message instead of uploading.
- Two simultaneous first requests with the same idempotency key both execute (documented shortcut).

**Benchmarks:** chunker FastCDC + BLAKE3 ≈ 970 MiB/s per core (Go, 64 MiB input); WASM module 22 KB.

## CP3: Chunking, dedup and compression (2026-12-07)

**Built**

- `pkg/chunker`: FastCDC (min 256 KiB, avg 1 MiB, max 4 MiB, normalisation 2) with a committed gear table (splitmix64, seed "SYNCVAUL"), BLAKE3 chunk IDs, golden vectors, property tests (determinism, reassembly, ≤3 chunks change after an insert/delete in 100 MiB, streaming == batch) and a fuzz test.
- `pkg/compress`: zstd per chunk only when it saves ≥5%, decode bounded to 4 MiB (no decompression bombs), pinned cross-language vectors.
- WebAssembly via TinyGo: `chunker.wasm` (22 KB) for chunking/hashing and a lazily loaded `zstd.wasm` (229 KB, ~110 KB gzipped) built from the same Go code, so browser and desktop produce byte-identical chunks and stored bytes. CI checks the golden vectors in both Go and WASM.
- Full StartUpload/CommitUpload flow uploads only missing chunks (dedup per namespace; CP2 already used it). The web now stores zstd when it helps and decodes zstd on download.
- Resumable uploads after a reloaded page: in-flight sessions persisted in IndexedDB; re-selecting the file verifies size, lastModified and every chunk hash, then sends only what `GetUploadSession` reports missing.
- `make bench` writes `docs/bench/results.md`; the delta-sync bench runs through the real protocol against Postgres, Valkey and SeaweedFS.

**Decisions for your review** (made autonomously)

- zstd in the browser is a TinyGo build of `pkg/compress` (no JS dependency). It uses `-gc=leaking` (conservative GC stalled for seconds) and replaces the instance once it passes 256 MiB of memory.
- Web chunks are zstd-encoded twice (while hashing, and again at PUT time) to avoid holding compressed chunks in memory; the encoder is deterministic and stored sizes are asserted.
- Resume requires re-selecting the file (browsers cannot reopen files); File System Access handles were not used.
- The delta-sync bench asserts the spec's target only for the in-place 1 MiB overwrite; insert and delete are reported.

**Known gaps**

- The delta-sync bench is not run in CI (about 50 s and 1 GiB RAM); `make bench` runs it locally.
- Browser memory with the leaking zstd module was measured in Node only; Safari/WebKit untested.

**Benchmarks** (`make bench`, i7-1260P, Go 1.27.4; see docs/bench/results.md)

| Edit to a 500 MiB file        |            Bytes uploaded |
| ----------------------------- | ------------------------: |
| overwrite 1 MiB in the middle | 2.48 MiB (target < 5 MiB) |
| insert 1 MiB in the middle    |                  2.21 MiB |
| delete 1 MiB                  |                  4.63 MiB |

Chunking throughput (FastCDC + BLAKE3, one core): ~750–1000 MiB/s (target ≥ 500 MiB/s).

## CP4: Versions and trash (2026-12-07)

**Built**

- `ListVersions`, `RestoreVersion` (a new version with origin `restore` reusing the old chunk list: no bytes copied, no storage I/O), `ListTrash` (top-level items, days left, original path), `RestoreFromTrash` (restores the subtree deleted with the item; to the root if its parent is gone; `name (restored YYYY-MM-DD HHmm).ext` on a clash), `Delete{permanent}` for trashed items.
- Retention job (startup + every `RETENTION_INTERVAL`, default 1 h, advisory-locked): purges trash older than 30 days; after 30 days keeps the newest 50 versions per file, never the current one. Chunk `ref_count`s stay exact; objects are removed by chunk GC in CP9.
- Web: version-history drawer (download or restore any version), "Upload new version", Trash page with restore and delete forever.
- Tests: 4 integration tests (restore without new chunks, trash flows, permissions, retention with a fake clock; each checks ref_counts against `version_chunks`) and Playwright 24/24 on desktop and phone.

**Decisions for your review** (ADR 0006, made autonomously)

- Tree writes in a namespace (create folder, delete, restore, permanent delete, commit) now share the per-namespace lock that `Move` used, and re-check the parent under it. This closes a CP2 race where a file created inside a folder being deleted became live-but-hidden, which purging would have destroyed. Cost: tree writes within one namespace serialise.
- Contract addition: `DeleteRequest.permanent` (the spec's Trash page needs "delete forever").
- "Upload new version" added to the file actions (needed to create versions from the web).

**Known gaps**

- `change_log` rows for these actions arrive in CP5 (call sites marked).
- Deleted folders that already contain a live file (from the old CP2 race) stay in trash until CP7's "recreate the folder around it".

**Benchmarks:** n/a

## CP5: Change log and realtime (2026-12-07)

**Built**

- `change_log` written in the same transaction as every tree mutation (create folder, commit, move, delete incl. subtree, restore, restore version, permanent delete, retention purge); `device_cursors`; compaction after 90 days with a per-namespace floor so older cursors get `CURSOR_EXPIRED`.
- `SyncService`: `ListChanges` (seq order, pages of ≤1000, `has_more`, current file state per change), `WatchChanges` (server stream; one Valkey subscription per instance fanned out in-process; heartbeat every 25 s refreshing `presence:device:{id}`; revoking a device closes its streams on every instance), `GetTreeHash` (pkg/merkle over live rows, cached in Valkey `merkle:{ns}` tagged with the seq it was computed at).
- `pkg/merkle`: folder hashing and a level-by-level diff, tested against brute force over 2000 random tree pairs; `GetTreeHash` is tested against a brute-force recomputation.
- Web: one live stream per tab; on an event it reads `ListChanges` from its cursor and refreshes affected views; reconnects with backoff, polls every 60 s while disconnected, pauses in hidden tabs; "Live / Reconnecting…" indicator.
- Tests: change rows per mutation (and none on rollback), paging over 2500 changes, `CURSOR_EXPIRED` after compaction, fan-out across two server instances (~10 ms), revocation closing a stream on the other instance, tree-hash vs brute force; Playwright 32/32 incl. live updates across two tabs and two devices.

**Decisions for your review** (ADR 0007, made autonomously)

- Change rows are written while holding the namespace tree lock, so seq order equals commit order and cursors never skip a row.
- New table `change_log_floor` (not in the spec) records how far compaction has gone per namespace.
- A new stream first sends each watched namespace's current seq; afterwards only the latest seq per namespace is kept for slow clients (no unbounded backlog).
- A client cancelling any RPC is now a quiet `Canceled`, not a logged internal error.
- `ListChanges` returns each file's current state; chunk lists come from `GetDownloadPlan` rather than inline (keeps the change page small).

**Known gaps**

- A Valkey disconnect/reconnect of the hub subscription is not tested.
- The first `GetTreeHash` after a change recomputes the whole namespace tree (fine at current scale).
- The web's hidden-tab pause, 60 s poll and `CURSOR_EXPIRED` path have no automated test.

**Benchmarks:** n/a

## CP6: Desktop sync client (2026-12-08)

**Built**

- `syncvault` CLI: `login --server <url>` (opens `/link-device` in the browser; the signed-in web app registers the device and form-POSTs its tokens to a one-shot listener on 127.0.0.1, checked by a random `state`; `--password` for headless machines), `start [--headless]`, `status`, `pause`, `resume`, `conflicts`, `logout`. The running daemon is controlled over a token-protected local HTTP API. Refresh tokens live in the OS keychain; `SYNCVAULT_HOME` lets several clients run on one machine.
- Sync engine: local state in SQLite (`~/.syncvault/state.db`: per-path file ID, version, size, mtime, hash, chunk list; cursors; upload sessions); startup walk (re-hash only when size/mtime changed) then Merkle resync; `syncthing/notify` watcher debounced 500 ms per path with a 1 s size/mtime stability check; hourly rescan; ignore rules (defaults plus `.syncvaultignore`, gitignore syntax); 4 parallel chunk uploads and 4 downloads; uploads resume from `upload_sessions`; `WatchChanges` → `ListChanges`, reconnect with backoff and 60 s polling; downloads via `.syncvault/tmp` and an atomic rename, tagged so the watcher does not echo them back; offline edits on both sides keep a conflicted copy.
- Tray (`fyne.io/systray`): synced / syncing (with count) / paused / offline / error icons; menu with Open folder, Open web app, Recent changes (10), Pause/Resume, Settings (launch at login, bandwidth limit), Quit; a desktop notification when a conflicted copy is created.
- JSON logs rotated at 10 MB under `~/.syncvault/logs`.
- Web: `/link-device` page; signing in now returns you to the page you came from.
- `pkg/names`: conflict and restore names, moved out of the server so the client uses the same code (the client had a copy).
- Tests: unit tests for every client package; an in-memory fake server for engine tests (create/edit/delete, echo suppression, ignores, offline conflict, stale commit, delta edit, restart from cursor, determinism); `client/integration` runs two engines against the real server (Postgres, Valkey, SeaweedFS in testcontainers); Playwright 48/48 incl. two link-device tests. CI builds and tests the client natively on Linux, Windows and macOS.

**Decisions for your review** (made autonomously)

- Dependencies not named in the spec: `github.com/zalando/go-keyring` (OS keychain: Windows Credential Manager, macOS Keychain, Secret Service on Linux), `golang.org/x/term` (password prompt for `login --password`). Spec-named: `syncthing/notify`, `fyne.io/systray`, `modernc.org/sqlite`. `pkg` now depends on `golang.org/x/text` (already used by the server) for NFC in `pkg/names`.
- Device linking uses the existing `RegisterDevice` RPC from the signed-in web app, so there is no contract change. The tokens travel by a top-level form POST to `127.0.0.1:<port>`; the page accepts only a numeric port and never another host.
- Conflict names now replace `\` in the device name as well as `/` (Windows hostnames reach disk through the client).
- `make test` turns off `checkptr` for `syncthing/notify` only: under `-race` it rejects that package's Windows `ReadDirectoryChangesW` buffer casts.
- The macOS tray needs cgo, so `make build`'s cross-compiled darwin binaries are headless-only; CI's native macOS job builds the tray version.

**Known gaps**

- Viewer-role read-only folders arrive with sharing (CP8); the full conflict rules table and move detection in CP7.
- The tray was exercised on Windows only; Linux and macOS are compile- and CI-checked, not looked at.
- Playwright's first run after `make dev` can time out on cold Vite/wasm builds (5 failures, all passing on the rerun).

**Benchmarks** (`client/integration`, i7-1260P, all containers local)

| Measure                                     | Result                     |
| ------------------------------------------- | -------------------------- |
| CP6 demo: file written on A complete on B   | 1.62–1.70 s (target < 5 s) |
| Edit in B appears in A                      | 1.63 s                     |
| 20 MiB file, small edit: bytes uploaded     | 1.17 MB (5.6%)             |
| Restarted device catches up from its cursor | 118 ms                     |

## CP7: Conflicts, moves and the deterministic simulator (2026-12-08)

**Built**

- Conflict rules, each with an engine test (`client/syncengine/rules_test.go`) and, for the server's part, an integration test (`server/cmd/server/conflicts_test.go`): stale edit → conflicted copy; edit on a file deleted elsewhere → the server revives the file and the deleted folders above it (not their other contents), renaming with `(restored …)` on a clash; two moves → last wins, no re-upload; taken name (case-insensitive) → conflicted copy; folder deleted while holding unsynced edits → the edits survive and the folder is recreated; local change vs newer server version → local conflicted copy, then the server version.
- Move detection: a local delete is held for 2 s; a new file whose hash matches a synced file now missing from disk becomes `Move`, in either event order; a new folder holding every synced child of a missing folder becomes a folder `Move` (empty folders match by name). The other devices rename instead of downloading.
- `sim/`: 3–5 devices running the real engine (`client/syncengine`) against an in-memory server model (`client/syncengine/memserver`) inside `testing/synctest` bubbles. Random creates, edits, renames, folder moves and deletes; faults: dropped requests, lost responses (a commit applied but its reply lost, as in a restart), failed chunk transfers, engine crashes, disk full, missed watcher events, delayed change notifications, devices offline, clock skew. After the run every device is brought online until quiet, then the invariants are checked: identical trees on every device and the server; every chunk of every committed version stored and every ref count equal to its uses; every content a device wrote, and the user did not overwrite or delete, exists as a file or a version. `make sim SEED=<n>` replays a seed exactly (a test checks that two runs make identical calls); `SIM_TRACE=1` prints every call and the engines' logs.
- 10,000 seeds pass. CI runs 1,000 per push and 100,000 nightly (10 shards).

**Bugs the simulator found** (all fixed, each now covered by the seeds that found it)

- A remote move overwrote an unsynced local file or folder at the destination; it now becomes a conflicted copy.
- Files carried along by a remote folder move, or deleted under it, were not re-checked until the hourly rescan.
- A folder kept because it held unsynced edits was never recreated on the server.
- A commit whose reply was lost, replayed later, could record a file the server had since moved or deleted.
- A self-write tag that never got its watcher echo made a later identical file invisible to the engine.
- Case-only folder clashes (`B` and `b` on a case-sensitive disk) retried forever; the local folder now moves aside as a conflicted copy.
- The Merkle resync placed files through a parent folder's stale local path after a server-side folder move.
- A folder renamed on the server only in case (`b` → `B`) was adopted by name when the device had its own unsynced `B`, leaving one folder at two local paths; the server's rename is now applied first and the local folder kept as a conflicted copy.
- A conflicted copy made while applying a remote move could be matched, by move detection, to the very file being moved.
- The simulator's in-memory disk renamed subtrees in map order and let a folder move into itself, so a seed did not always replay the same way; it now behaves like a real disk (and has a unit test).
- `pkg/compress` created its zstd pool lazily, which broke under `testing/synctest`; it now warms up at init.

**Decisions for your review** (made autonomously)

- `client/internal/syncengine` and `client/internal/localdb` moved to `client/syncengine` and `client/localdb`: Go's `internal` rule kept the `sim/` module from importing them.
- The simulator runs the real client engine against `memserver`, an in-memory model of the server's sync semantics, not the real server (whose logic lives in Postgres transactions). The real server's conflict behaviour is pinned by its integration tests. Network faults are injected at the engine's API interface rather than through `net.Pipe`.
- Commits now revive deleted targets (`StartUpload` accepts a trashed file or folder); purged items still fail with `FAILED_PRECONDITION`.
- `make test` runs 20 seeds (under `-race`); `make sim` runs 1,000.

**Known gaps**

- The simulated disk is case-sensitive (Linux-like); case-insensitive Windows/macOS disks are not simulated.
- Clock skew changes device clocks only; the server model uses one clock. No injected chunk corruption (checksums are covered by unit tests).
- The change stream is modelled as direct, sometimes-delayed notifications, not `WatchChanges`.

**Benchmarks:** the simulator runs ~0.1 s per seed on one core (10,000 seeds in about 17 minutes).

## CP8: Sharing, public links and quotas (2026-12-16)

**Built**

- Contracts: `ShareService`, `LinkService` and `AccountService`, `MoveRequest.new_namespace_id`, and `FileInfo.mount_namespace_id` to mark mounts. Migration 00004.
- Sharing: a shared folder's subtree moves into its own namespace in one transaction (its chunks are copied server-side first). The folder becomes the owner's mount; each member gets a mount at the top of their root, renamed `Photos (from Asha)` on a clash. Viewer and editor roles, role changes, removing members and leaving a share. Nested shares are refused.
- `WatchChanges` follows memberships: a stream starts watching a namespace as soon as the user is added and drops it when they are removed (Valkey `user:{id}:memberships`).
- Moves into and out of shares, with write access needed at both ends.
- Public links at `/s/{token}`: server-rendered HTML with no JavaScript, hashed tokens, argon2id passwords with an HMAC unlock cookie, expiry, download limit, revoke, per-IP rate limits, and downloads that check every chunk's hash. Every failure is a bare 404.
- Quotas: checked at `StartUpload` and charged atomically at commit; an overrun rolls the whole commit back (`QUOTA_EXCEEDED`). The web app's storage bar shows used, quota, and savings from dedup and compression.
- Account deletion after re-authentication by password or passkey.
- Web: share dialog, Shared with me, link creation and management, and storage settings. Viewer folders hide every write action.
- Desktop: one sync engine per mount, each under `<StateDir>/shares/<namespace>`. In view-only mounts the files are read-only on disk, and a local edit is undone from the server's copy.
- Tests: an integration test calls every RPC as owner, editor, viewer and outsider (`TestSharePermissionsForEveryRPC`). Other integration tests cover membership changes, cross-namespace moves, quotas, links and account deletion. The client integration tests cover shared folders on desktop, and Playwright covers sharing, links, settings and account deletion.

**Decisions for your review** (made autonomously; details in ADR 0008)

- A mount is a `files` row with `mount_namespace_id` set, so mounts list, rename and sync like folders.
- Sharing copies chunk objects into the new namespace (`CopyObject`) so that every storage key keeps its namespace prefix for CP9's GC. The cost is one server-side copy per chunk the first time a folder is shared.
- A cross-namespace move gives items new ids; their history stays in the source's trash for 30 days.
- `CreateLink` ignores `idempotency_key`: storing a replay would keep the token in plain text.
- The owner is charged for a newly shared folder without a quota check, so sharing never fails on quota.
- New setting: `QUOTA_BYTES_DEFAULT` (5 GiB).

**Known gaps**

- Chunk copies released by sharing or by cross-namespace moves count toward quota until chunk GC removes them (CP9). The same goes for chunk objects left behind by a deleted account.
- Invites must name existing accounts; there are no email invitations.
- Read-only view mounts were exercised on Windows (read-only attribute) and in MemFS; Linux and macOS permission bits are CI-checked only.

**Benchmarks:** none new in this checkpoint; sharing cost scales with the number of chunks in the folder.

## CP9: Garbage collection, observability and performance (2026-12-16)

**Built**

- Chunk GC in `server/internal/gc`, started by the server next to the retention job:
  - **Sweep** (hourly): unreferenced chunks older than the 24-hour grace are deleted from storage, then from the table, and their stored bytes are given back to the owner's `used_bytes` in the same transaction.
  - **Mark-and-sweep** (weekly): recounts every chunk's references from `version_chunks`, repairs drift under row locks, and exports the drift and any referenced-but-missing chunk rows as metrics.
  - **Orphan cleanup** (daily): bucket objects with no `chunks` row and older than 48 hours are deleted. This reclaims the objects of deleted accounts and the chunk copies released by sharing and cross-namespace moves (the CP8 gaps).
  - **Scrubber** (daily): re-reads a random sample of chunks, decodes them and checks size and BLAKE3; corrupt and missing chunks are counted and logged by namespace and hash.
  - One Postgres advisory lock means only one instance runs GC at a time. All timings are settings (`GC_GRACE`, `GC_INTERVAL`, `GC_MARK_SWEEP_INTERVAL`, `GC_ORPHAN_AGE`, `GC_ORPHAN_INTERVAL`, `SCRUB_INTERVAL`, `SCRUB_SAMPLE`) and the code takes an injectable clock.
- `Blob.List` for the orphan scan; migration 00005 (two indexes, no table change).
- Metrics on `/metrics`: RPC latency histograms by procedure and code, bytes uploaded and downloaded, dedup and compression ratio, chunks and stored bytes, GC deletions, orphans, drift, scrub results, job errors and last-success times, open `WatchChanges` streams, commit conflicts and quota rejections, plus Go and process metrics. No labels carry file names or user data.
- Grafana dashboard `deploy/grafana/dashboards/syncvault.json`, provisioned from `deploy/grafana/provisioning/dashboards/`; checked by loading it in a throwaway Grafana 13.2.7 container.
- `deploy/k6/metadata.js` and `make load`: 200 req/s of ListFolder, Stat, ListChanges, GetTreeHash and GetUsage with a p95 threshold of 100 ms.
- `make bench` now also reports dedup ratio and compression ratio, takes the best of three chunking runs, and prints `docs/bench/results.md`.
- Tests (`server/cmd/server/gc_test.go`, real Postgres, Valkey and SeaweedFS): sweep keeps chunks inside the grace period and takes them after it, frees `used_bytes`, skips while another instance holds the lock, and spares an unreferenced chunk a new upload is about to reuse; orphan cleanup (young orphans kept, foreign keys never touched, deleted-account objects reclaimed); mark-and-sweep repairs ref_count drift in both directions; the scrubber finds a corrupted and a deleted object; `/metrics` serves the expected series.

**Decisions for your review** (made autonomously; details in ADR 0009)

- `ExistingChunks` restarts the grace period of unreferenced chunks it reports as present. That is what makes the 24-hour grace protect uploads in flight; `GC_GRACE` must stay at or above the 24-hour session lifetime. As a second guard, `CommitUpload` row-locks the chunks it counts as already stored and aborts (`Aborted`, "call GetUploadSession") if one has been swept, so a commit can never record a chunk whose object is gone (`TestCommitFailsWhenGCTookAReportedChunk`).
- New dependency: `github.com/prometheus/client_golang` (the spec names Prometheus). Its `testutil` package is used in tests.
- Migration 00005 adds `chunks_unreferenced_idx` and `version_chunks_hash_idx`. If another branch also adds a 00005, renumber one.
- `/metrics` is served on the API port, unauthenticated, as the spec's route table says "internal network only"; CP10's proxy must not route it.
- Upload bytes are counted at commit and download bytes when a plan is issued, since clients move chunks straight to the store.
- The scrubber skips encrypted namespaces (keyed hashes; CP11).
- Mark-and-sweep, orphan cleanup and the scrubber first run 5 minutes after boot; the schedule is not persisted.
- `docker-compose.yml` mounts `deploy/grafana/dashboards`; an already running Grafana needs `make dev` re-run (or a container restart) to pick it up.

**Known gaps**

- The mark-and-sweep does not recompute `users.used_bytes`; only GC deletions adjust it.
- Rate and latency metrics cover unary RPCs; `WatchChanges` is counted as an open-stream gauge only, and plain HTTP routes (public links) have no latency histogram.
- The k6 run is on a laptop with the database, store and server all local; it says nothing about a 2 vCPU VM.

**Benchmarks** (12th Gen Intel i7-1260P, 16 logical CPUs, Windows, Go 1.27.4; full tables in `docs/bench/results.md`)

- Delta sync, 500 MiB file: overwrite 1 MiB uploads 2.48 MiB (2 chunks); insert 2.21 MiB; delete 4.63 MiB. Target under 5 MiB.
- Chunking, FastCDC + BLAKE3, one goroutine: 865 MiB/s (target at least 500).
- Dedup ratio over four versions of the 500 MiB file: 3.93x. Compression: 4.30x on this repository's text sources, 1.00x on random data (stored raw).
- k6, 200 req/s for 60 s (12,001 requests, mixed metadata RPCs, server logging to a file, Postgres and SeaweedFS in Docker): p95 12.76 ms, p99 19.1 ms, max 100 ms, 0 failures. Target p95 under 100 ms on a 2 vCPU VM; this is a laptop, so treat it as headroom, not proof.

## CP10: Cloud deployment and live demo (2026-12-16)

**Built**

- `deploy/docker-compose.prod.yml` (project `syncvault-prod`): Caddy with automatic HTTPS, API server, Postgres 18, SeaweedFS, Valkey, Prometheus, Grafana and a backup sidecar. Pinned images, healthchecks, `restart: unless-stopped`, named volumes. Only Caddy is published (80/443); Grafana binds 127.0.0.1 only. `.env.prod.example` documents every setting.
- `deploy/Dockerfile.server` (Alpine, non-root, static binary, `/readyz` healthcheck) and `deploy/Dockerfile.web` (TinyGo WASM, Vite build, baked into `caddy:2.10-alpine`). `deploy/Caddyfile` proxies only `/syncvault.v1.*`, `/s/*`, `/healthz` and the chunk bucket path; `/metrics` and `/readyz` are 404; everything else is the SPA with `index.html` fallback.
- Verified locally with `DOMAIN=localhost`, `TLS_MODE=internal`, ports 8088/8443: all services healthy; Playwright `auth`, `files`, `uploads` and `sharing` specs (15 desktop tests: passkeys, multi-chunk upload and download through Caddy and SeaweedFS, resumed upload, public links with password and limit) passed against `https://localhost:8443`. Playwright now honours `E2E_BASE_URL` (no dev server, HTTPS errors ignored).
- Backups: `deploy/backup` (`backup.sh`, `restore.sh`, `postgres:18-alpine` image). Daily `pg_dump -Fc` at `BACKUP_AT`, retention `BACKUP_RETENTION_DAYS`, optional off-site upload to any S3 endpoint (curl SigV4; tested against the in-stack SeaweedFS), healthcheck on dump age. `deploy/test-backup.sh` registers a user through Caddy, backs up, drops the database, restores and logs in again: passes. `docs/operations.md` covers backup, restore, upgrade and secret rotation.
- `.github/workflows/release.yml`: on `v*` tags builds the client for windows/amd64, linux/amd64 and darwin arm64+amd64 (native macOS runner, cgo tray), writes `SHA256SUMS`, creates the GitHub release and pushes the server image to GHCR. `workflow_dispatch` is a dry run (artifacts only). Passes actionlint.
- README: demo GIF (`docs/media/demo.gif`, recorded with `web/scripts/record-demo.mjs` and `docs/media/make-gif.sh`), Mermaid architecture diagram, Deploy it, benchmarks placeholder, ADR index. ADR 0011.

**Decisions for your review** (details in ADR 0011)

- Server image is Alpine rather than distroless so the healthcheck can use `wget`; adding a health subcommand would have meant server code changes.
- SeaweedFS takes its S3 identity from `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`, not `s3.json`.
- No `ACME_EMAIL` setting: Caddy rejects an empty `email` and a conditional global block is awkward. Certificates work without one.
- The Postgres dump does not include chunk bytes (SeaweedFS volume); operations.md says to snapshot that volume too.
- No new code dependencies. Tools used: Docker images `golang:1.27-alpine`, `tinygo/tinygo:0.45.0`, `node:22-alpine`, `caddy:2.10-alpine`, `postgres:18-alpine`; ffmpeg 9.1 (downloaded to `~/tools`) for the GIF.
- Workflow action versions (`download-artifact@v7`) follow the `@v7` already used in `ci.yml`; actionlint does not check that they exist.

**Known gaps**

- Your remaining steps: (1) a domain pointed at a VM, (2) copy `.env.prod.example` to `.env.prod` and fill it in, (3) run the compose command. Then push, tag `v0.1.0` to exercise the release workflow (the coordinator does this), and put the live link in the README.
- Never run against a real domain: Let's Encrypt issuance, HTTP-to-HTTPS redirect on port 80, HTTP/3 and the real VM firewall are untested. The local HTTP redirect points at port 443 because of the test port mapping.
- Release workflow is only linted, not run; macOS amd64 is cross-compiled with cgo on an arm64 runner. Binaries are unsigned and not notarized.
- Prometheus scrapes `server:8080/metrics`, which CP9 adds; the dashboard is CP9's. The prod Grafana uses the same provisioning directory as dev.
- The backup healthcheck only checks the local volume; a failed off-site upload prints an error but the dump is kept and the container stays healthy.
- Safari passkeys still need your macOS check. Benchmarks section of the README is a placeholder for CP9's numbers.

## CP11: End-to-end encrypted vaults (2026-12-16)

**Built**

- Contracts: `KeyService` (`SetupKeys`, `GetMyKeys`, `ChangePassphrase`, `GetPublicKey`, `CreateVault`, `PutNamespaceKeys`, `GetNamespaceKey`), `SharedFolder.encrypted`, `KEYS_NOT_SET_UP`. Migration 00020 (`user_keys`, `namespace_keys`; numbers 5 to 19 are left free for parallel checkpoints).
- `pkg/crypto`: Argon2id passphrase wrapping, X25519 sealed boxes, XChaCha20-Poly1305 chunks, keyed BLAKE3 chunk IDs and the recovery key format, all pinned by JSON vectors shared with the web tests.
- Server: vault creation (a namespace, its mount and the owner's key in one transaction), key storage, vault upload rules (raw chunks of size + 40), and `ShareFolder` that refuses invitees without a sealed key. Public links and cross-namespace moves on vaults are refused.
- Desktop: the engine encrypts and decrypts vault chunks per mount; `syncvault keys setup|unlock|lock|passphrase` and `syncvault vault create|share`; a locked vault is reported in `status` and picked up within a minute of unlocking.
- Web: Settings "Encryption" card (setup, one-time recovery key with the unrecoverable-data warning, unlock by passphrase or recovery key, change passphrase), New vault, vault badge and lock banner, encrypted upload and download, and key sealing in the share dialog. The chunker WASM gained `hash_keyed`.
- Simulator: every even seed runs a vault; the in-memory server enforces vault rules and the run asserts no stored byte holds plaintext.
- Tests: `TestNoPlaintextInDatabaseOrBucket` scans every table and bucket object (with a control upload to a normal folder proving the scan can find plaintext); key setup/recovery, dedup, sharing and guards; `TestVaultOnDesktop` (two desktops and a real server); Playwright `vault.spec.ts` (browser output checked against Go vectors, then setup, recovery, upload, download, lock, share).

- Plaintext from a vault never reaches the root namespace. A `.syncvault/vault` marker in each vault folder makes the root engine refuse to upload it. A member who loses a vault keeps unsynced edits on their own computer only, and a share lost while the client was off or the vault locked is cleaned up on the next start (`TestVaultOnDesktop`).

**Decisions for your review** (made autonomously; details in ADR 0010)

- Chunk nonce is synthetic (keyed BLAKE3 of the chunk ID), not random: clients re-encode chunks at upload time and must reproduce the bytes whose SHA-256 was announced. The spec said "random nonce".
- Vault chunks are never compressed (size side channel) and never deduplicate across vaults or users.
- Removing a member deletes their key rows but cannot revoke what they already decrypted (key rotation was added afterwards; see the "Vault key rotation" entry).
- File names, sizes, tree and chunk equality inside a vault stay visible to the server.
- Public links on a vault and moves into or out of one are refused.
- Argon2id defaults to 64 MiB, 3 passes so phone browsers cope.
- The web keeps the unlocked private key in `sessionStorage` until sign-out or "Lock now".
- `libsodium-wrappers-sumo` moved from a dev to a runtime dependency; no new Go modules. Added `ChangePassphrase` and `CreateVault` RPCs beyond the spec's list.

**Known gaps**

- Chunk GC and the scrubber (CP9) must skip encrypted namespaces: the server cannot verify a keyed hash.
- Desktop shares vaults by CLI only; no desktop UI for unlock beyond the CLI.
- No key fingerprints to check a recipient's public key; no encrypted names.
- Passkeys and vaults in Safari are untested.

**Benchmarks:** none new. A vault chunk costs 40 bytes over its size; Argon2id unlock takes about a second in the browser.

## Vault key rotation (2026-12-16)

**Built**

- Key epochs (ADR 0012, migration 00021). `namespaces.key_epoch` is the current epoch; `namespace_keys` holds a sealed key per (vault, member, epoch); `upload_sessions.key_epoch` records what an upload encrypted under.
- `KeyService.RotateNamespaceKey` (owner or editor; the new key must be sealed to every current member and nobody else, else `FAILED_PRECONDITION`; compare-and-set on the epoch, `STALE_KEY_EPOCH` when someone else rotated first) and `ListVaultMembers` (member public keys to seal to). `GetNamespaceKey` returns the current epoch and the caller's key for every epoch; `PutNamespaceKeys` takes an epoch per key; `ShareFolder` on a vault needs the invitee's key at the current epoch.
- `StartUpload.key_epoch` must be the current epoch, and is checked again at commit under a row lock, so nothing is committed under an old epoch after a rotation (`STALE_KEY_EPOCH`). New `pkg/apierr` reads and writes error reasons for clients.
- Desktop: the engine keeps a keyset per vault, decrypts a chunk under whichever epoch fits, encrypts new chunks under the current one, and on `STALE_KEY_EPOCH` or an unreadable chunk fetches the keys again and redoes the work. `syncvault vault rotate <name>` and `vault remove <name> <email>` (remove plus rotate); `vault share` seals every epoch for the invitee.
- Web: keyring per vault with epoch-aware download and upload (a stale tab is refused once and redoes the upload under the new key); "Rotate key" in the share dialog; removing a vault member also rotates.
- Rotation is required after a departure (follow-up, migration 00022): `RemoveMember`, `LeaveShare` and `DeleteAccount` set `namespaces.rotation_required`; vault `StartUpload` and `CommitUpload` are refused (`ROTATION_REQUIRED`, checked under the same row lock as the epoch) until `RotateNamespaceKey` clears it. Desktop engines (and the simulator's) and the web app rotate by themselves on the refusal and retry; a locked desktop keeps the upload queued. `ShareFolder` on a vault checks the invitee's key at the current epoch under the epoch lock, so an invite and a rotation cannot both miss each other (`STALE_KEY_EPOCH` for the invite, a retried `FAILED_PRECONDITION` for the rotation); CLI and web retry after sealing the new key.
- Tests: `TestRotationRequiredAfterDeparture` (removal, leaving and account deletion each set the flag; uploads and a session begun before the departure are refused; rotation clears it), `TestInviteRacesRotation` (invite and rotation interleaved both ways with a held row lock), `TestVaultAutoRotatesAfterLeave` (desktop), simulator departures with a no-leaked-key invariant, a Playwright removal from another tab followed by an automatic rotation on upload, and: `TestVaultKeyRotation` (rights, every-member rule, wrong epoch, lost race, removed member has no key rows, old content still readable by remaining members, old-epoch uploads and a session begun before the rotation refused, new content unreadable with the old key, late member gets all epochs), `TestNoPlaintextInDatabaseOrBucket` now also rotates and uploads under epoch 2, `TestVaultKeyRotationOnDesktop` (removal and rotation while two desktops sync, a later member reads both epochs, the removed member's old key opens only old content, rotation by an editor), a `vault.Manager` unit test, simulator rotations in even seeds (the run fails when the engine's refresh is disabled), and Playwright (rotate, upload from a stale tab, remove a member).

**Decisions for your review** (details in ADR 0012)

- Lazy rotation: nothing is re-encrypted. A removed member keeps what they could already decrypt; new content is under a key they never had.
- Chunks carry no epoch marker; readers try their keys newest first and the AEAD tag picks the right one. Format and sizes unchanged.
- New epoch means new chunk IDs, so a touched file is stored again after a rotation and dedup against the old epoch is lost; untouched files are not re-uploaded.
- The server forces the rotation after any departure (flag plus refused uploads). Owner and editors can also rotate on demand; the removal flows in the web UI and CLI do remove plus rotate.
- Rotation needs the caller to be unlocked and every member to have encryption keys (always true for a vault member).

**Known gaps**

- A locked desktop cannot rotate; its uploads to a vault that owes a rotation stay queued until it is unlocked or another member's client rotates. If every owner and editor is gone or locked, uploads are blocked until someone unlocks.
- Old versions and trash keep their old-epoch chunks; they are unreadable to anyone who lacks that epoch's key, but removed members still hold it.
- Desktop and web pick up a rotation lazily (on a refused upload or an unreadable chunk), not by a live notification.

## Known gaps closed (2026-12-16)

**Built**

- Desktop bandwidth limit (CP6 gap). `client/internal/throttle` is a small token-bucket limiter (stdlib only). `api.Client` holds one limiter per direction; `Namespace()` copies share them, so the root engine and every mount use one limit. The chunk PUT body and the GET response body are wrapped in 16 KiB reads, so concurrent transfers interleave. The tray (`SetBandwidth`) calls `Client.SetBandwidth` and the daemon applies the saved value at start; changes take effect at once, also mid-transfer. 0 is unlimited. The PUT keeps `ContentLength` and `GetBody` so the transport can still replay it.
- Streaming vault downloads (CP11 gap). Vault files of 64 MiB or more are decrypted chunk by chunk (4 in flight, written in order) into a file chosen with `showSaveFilePicker`; a failure aborts the writable so no partial file remains. Without the API, a vault file is built in memory as before up to 1 GiB; larger ones are refused with a message pointing to the desktop client or a Chromium browser. Non-vault downloads and vault files under 64 MiB are unchanged. Code: `web/src/upload/ordered.ts`, `download.ts`.
- Paged GC (CP9 gap), migration `00040_gc_cursors`. Orphan cleanup lists the bucket with `Blob.ListPage` (S3 `StartAfter`), checks each page's keys in one `StoredChunkKeys` query and saves the last key in `gc_cursors`; a run stops after `GC_ORPHAN_PAGES` pages (default 1000 of 500 keys) and the next run resumes, wrapping at the end of the bucket. The scrubber reads `ScrubBatch` (`(namespace_id, hash) > cursor ORDER BY namespace_id, hash LIMIT n`, an index walk) from a saved cursor, wrapping at the end of the table.
- Tests: limiter unit tests with a fake clock (throughput, live change to and from unlimited, shared across goroutines); a `PutBlob` replay test; `TestTwoDevices` subtest where a 1 MiB file takes at least 3.5 s at 256 KiB/s and is fast again after the limit is lifted (real server); `node:test` for the download pipeline (order, concurrency bound, abort on failure; `npm run test:stream`, in CI); a Playwright test of a 9 MiB multi-chunk vault file streamed byte-identical; `TestOrphanCleanupPagesAcrossRuns` (page size 3, one page per run, resumes until the pass ends) and `TestScrubWalksTableAcrossRuns`.

**Decisions for your review**

- The limit is per direction (upload and download each get the full KiB/s), not a combined cap, and it applies to chunk bytes only, not API calls.
- Cursors live in a Postgres table, not Valkey: they must survive a cache flush, and GC already holds a Postgres advisory lock.
- The scrubber is now deterministic (a full pass in key order across runs) rather than random; a pass over N chunks takes N / `SCRUB_SAMPLE` runs. The ordering skips rows of encrypted namespaces by filtering, so a table that is mostly encrypted scans more per batch.
- 64 MiB streaming threshold and 1 GiB in-memory cap are constants in `download.ts`.

**Known gaps**

- The save picker itself is not automated: the Playwright test stands in a recording handle, so the real native picker and a real disk write are untested. Streaming is Chromium-only (Safari and Firefox fall back to memory with the 1 GiB cap).
- Bandwidth throttling does not cover the API calls or the vault CLI's own client.
- A chunk deleted between two orphan pages is simply not seen; an object uploaded during a pass may be missed until the next pass.

## S4: Move CRDT (2026-12-16)

**Built**

- Design (ADR 0013): the server's commit order is the move order, so there is no undo-do-redo; Kleppmann's per-move cycle test runs under the namespace tree lock. A `Move` that would put a folder inside its own subtree now fails with `FAILED_PRECONDITION` and the new reason `MOVE_CYCLE` (was `INVALID_ARGUMENT`); the memserver mirrors it.
- Engine: on `MOVE_CYCLE` the losing device renames the folder back to its synced path, edits inside included, queues it and pulls; the server's winning move then arrives through the change log. The folder is never deleted or re-created.
- Engine: a pull waits (up to 200 local steps) while a queued path is a new folder holding every child of a synced folder that vanished (a move), so a move made offline reaches the server before other devices' moves are applied around it. A `NOT_FOUND` on a local step forces a pull first.
- Engine: a `Move` that failed on the network is retried before the old path's held-back delete is sent. A remote move whose destination is still inside the folder here, or a new folder whose path the state still gives to another item, first re-checks the folders involved top-down, so the engine never renames a folder into itself or loses state.
- Simulator: quiesce now repeats the 6-hourly Merkle resync until a full cycle changes nothing; folder-into-folder moves in the random ops, and `TestMoveScenarios` (7 scripted scenarios, 60 seeds each by default, `SIM_SCENARIO_SEEDS=<n>`; `SEED` replays one): A and B moved into each other, a three-device ring A→B→C→A, one folder moved to two parents, a move into a folder another device deletes, a move while another device edits inside, a move into the subtree of a folder that is moved concurrently, and moves interleaved with renames. Devices reconnect in a seeded order with the usual faults and a crash now and then.
- New invariants (every random run and scenario): the server's parent links have no cycle, orphan or deleted parent (`memserver.CheckTree`); every device's synced-state table is a tree (each entry's folder is a synced folder, each entry is on disk, no file id twice); in the scenarios, unless a missed watcher event or crash intervened, no folder is deleted or added, i.e. moves stay moves.
- Tests: `TestConcurrentMovesNeverMakeACycle` (real Postgres; rings of 2 to 4 folders moved by concurrent requests, exactly one move dropped each time, every folder still reaches the root); engine tests `TestMoveCycleLoserUndoesItsMove` (either device losing) and `TestMoveCycleKeepsEditsInsideUndoneFolder`.

**Bugs the simulator found**

- With the old rejection path the engine treated a dropped folder move like a blocked one: it deleted the old folder and created a new one at the destination. Every cycle scenario failed the "moves stay moves" check within the first few seeds (for example two folders became three), with new folder ids, lost history and duplicated structure, although no content was lost.
- A `Move` whose reply was lost (or whose request was dropped) was followed by the held-back delete of the old path, which deleted the moved folder on the server, and with it the edits other devices had made inside. Fixed by retrying the move first.
- Applying the winner's move on a device whose own tree was displaced (a folder placed under a folder still inside it, a path still held by a moved item, duplicate state rows for one id) broke seeds 2, 3665, 7058 and others of the random runs; the placement is now re-checked top-down.
- First attempt at "local work first" for every queued path broke shared-folder setup, and a version that also counted deleted folders let a local delete drop the state of children that had moved on the server (seed 927). It now applies only to folders not yet synced.

**Decisions for your review** (made autonomously)

- The winner of two conflicting moves is the one that reaches the server first, not the one made first (Kleppmann orders by timestamp). With a central server the result is still the same on every device.
- New `ErrorReason` `MOVE_CYCLE` (contract change, ADR 0013); old clients see an ordinary `FAILED_PRECONDITION` and retry.
- The engine undoes the loser by renaming on disk back to the synced path, not by recomputing a merged tree.

**Known gaps**

- Moves across namespaces (shared folders) use copy-and-delete and are not covered; a cycle across a mount cannot occur but is untested.
- If a watcher event for the new path is missed or the engine crashes, a folder move can still fall back to delete plus create until the rescan; no content is lost. The scenarios skip the "moves stay moves" check in those runs.
- A device that edits a file inside a folder moved elsewhere by another device gets an ordinary conflicted copy if both edited the same file; there is no move-aware merge of file content.
- The web UI does not special-case `MOVE_CYCLE`; it shows the server's message.

**Benchmarks:** 10,000 random seeds pass in 18 min (about 9 seeds/s, one core, `go test`); the 7 scenarios run 500 seeds each in about 50 s.

## Windows-only desktop, local CI (2026-12-18)

**Decisions**
- macOS is not a target (user's call): CI and the release workflow no longer run on macOS. The darwin code paths stay; they are built only on a Mac.
- GitHub-hosted Actions are unavailable (billing), so CI runs locally with act ([nektos/act](https://github.com/nektos/act), MIT) using the same workflow files; see "CI without GitHub Actions" in `CLAUDE.md`. act runs the Linux jobs; the Windows client job runs natively on the dev machine.

## Shared-folder fixes on the desktop (2026-12-21)

**Fixed**
- Renaming a shared folder could upload it as a new folder: the share's engine re-created the old folder before the root engine saw the new one. A missing share folder is now held for `MoveWindow`, like any other delete, before it is fetched again.
- On Windows, stopping a share's file watcher silenced the watcher of the whole sync folder (`syncthing/notify` mishandles stopping a nested watch), so local edits waited for the hourly rescan after any share was renamed, left or changed role. Shares no longer have their own watcher; the root's watcher passes their events on.

**Tests:** `TestSharedFolderOnDesktop` now renames in two steps, which fails every time without the first fix, and deletes a share locally, which failed on Windows without the second.

## Web theme, shadcn buttons, ARM images (2026-12-21)

- Colors: "graphite and teal" (user's choice), set once in `web/src/index.css` by redefining Tailwind's gray and blue. Public link pages use the same colors. Text pairs checked at 4.5:1 or better.
- Settings has Automatic, Light and Dark. The choice is kept per browser (`localStorage`), and Automatic follows the device.
- Buttons use shadcn/ui's Button (`web/src/components/button.tsx`, asked for by the user). New dependencies: `class-variance-authority`, `clsx`, `tailwind-merge`. The registry's current file imports a package named `cn`, which was not installed; `asChild` (radix-ui) was left out because nothing needs it. Text links stay as they were.
- Uploads wait until a shared folder has loaded; before, one started too early went to the wrong parent and failed.
- Production images cross-compile for ARM (`docker buildx build --platform linux/arm64`).
- Known gap: the web app has no manifest or service worker, so it is not an installable PWA, although the README and the spec say so.

## Live demo and limits for strangers (2026-12-21)

- The demo runs on one AWS t4g.small at https://vaultzen.duckdns.org. Production images cross-compile for ARM.
- Rate limits used Caddy's address for every visitor, so all visitors shared one login limit. `TRUSTED_PROXY` (fixed to `caddy` in the production compose file) now takes the visitor's address from the last `X-Forwarded-For` entry, and only when the peer really is that host.
- `MAX_ACCOUNTS` and `SIGNUP_LIMIT_PER_HOUR` limit password and passkey sign-ups (0 = off, the default). The count runs behind an advisory lock, so concurrent sign-ups cannot overshoot. The demo allows 10 accounts, 3 sign-ups an hour per address and 250 MiB per new account.
- `deploy/egress-cap.sh` stops Caddy at 80 GB sent in a month and limits the server to 100 Mbit/s, because AWS bills traffic above 100 GB.
- The nightly simulator runs had never started, because of GitHub's billing block; they start now that the repository is public. The first real one found a lost edit (seed 61585), fixed separately.
- Uploads wait until a shared folder has loaded; before, one started too early went to the wrong parent and failed.
- Known gaps: no off-site backups, file contents are not backed up, and unfinished uploads count against no quota until garbage collection removes them after 48 hours.

## Redesign (2026-12-21)

- Every page was redesigned on the graphite and teal colors: a sidebar on desktop, a tab bar on phones, a real file table, a floating selection bar, icons per file type (`lucide-react`) and a self-hosted font (Hanken Grotesk, OFL).
- Button motion is adapted from freefrontend.com's CSS button library (the user's pick): a rising fill, a slanted wipe for deleting, joined groups, a drawn tick. It stops under reduced motion.
- Sign-in, sign-up and link-device use GlassCard from bilalgursen/liquid-glass (MIT, copied verbatim to `web/src/components/liquid-glass`, loaded only there). Without WebGL2 or with reduced motion the card is plain. Phones get still glass: redrawing every frame ran at 15 fps with the processor fully busy.
- The glass is only for computers that can draw it: without a graphics card (including software WebGL), with two cores or fewer, or below 40 frames a second in its first moments, the page keeps the plain card and a still picture. Found by the browser tests: in software the glass held the page at 1 fps and the email field took 9 s to respond; now 0.16 s.
