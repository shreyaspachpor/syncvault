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
