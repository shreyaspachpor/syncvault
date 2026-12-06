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
