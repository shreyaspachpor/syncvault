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
