# ADR 0011: CP10 deployment shape

Status: accepted (CP10)

## Context

The spec's default deployment is everything on one VM behind Caddy with automatic HTTPS. CP10 turns that into a stack someone can bring up with a domain, one env file and one command, with backups, and adds a release workflow for the desktop client.

## Decisions

- **One compose file, `deploy/docker-compose.prod.yml`, read with `--env-file .env.prod`.** Run from the repo root. Compose reads `.env.prod`, not `.env`, so dev and prod settings never mix. Required secrets use `${VAR:?}`, so a missing one stops `up` with a clear message. The dev stack is untouched.
- **Caddy serves the web app and is the only public service.** The web build is baked into the Caddy image (`deploy/Dockerfile.web`, multi-stage: TinyGo for the two WASM modules, Node for the Vite build, then `caddy:2.10-alpine`). Caddy routes an explicit allow-list to the API (`/syncvault.v1.*`, `/s/*`, `/healthz`), forwards `/<bucket>/*` to SeaweedFS with the Host header kept (ADR 0005), answers 404 for `/metrics` and `/readyz`, and sends everything else to the SPA with an `index.html` fallback. API proxying flushes immediately because `WatchChanges` is a server stream. Hashed assets are cached immutably.
- **Certificates: automatic by default, `TLS_MODE=internal` for local tests.** Caddy's `tls internal` cannot be switched by a bare environment variable, so the Caddyfile imports `tls/${TLS_MODE}.caddy`; `auto` is an empty file. The local verification used `DOMAIN=localhost`, `HTTPS_PORT=8443` and the full Playwright suite with `ignoreHTTPSErrors` (`E2E_BASE_URL`).
- **`S3_PUBLIC_ENDPOINT` equals `WEB_ORIGIN`** in the stack: chunk URLs are signed for the public origin and Caddy proxies them, so browsers never see SeaweedFS and no CORS is needed.
- **SeaweedFS identity from environment** (`AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`), because `s3.json` cannot read secrets from the environment and committing a prod identity is not allowed.
- **Server image is Alpine, not distroless**: the healthcheck needs `wget`, and adding a health subcommand would mean editing server code outside this checkpoint. It runs as a non-root user and holds only the static binary. CGO is off.
- **Backups are a sidecar with plain shell** (`deploy/backup`, `postgres:18-alpine`, `pg_dump -Fc`, daily at `BACKUP_AT`, retention in days). Off-site upload uses curl's built-in SigV4 against any S3 endpoint, so no AWS CLI or new dependency. The healthcheck flags a missed night. Restore drops and recreates the database, then `pg_restore`; `deploy/test-backup.sh` is the automated round-trip test. Chunk bytes in SeaweedFS are not part of the dump (documented in `docs/operations.md`).
- **Grafana and Prometheus are not public.** Prometheus has no host port; Grafana binds `127.0.0.1` only and has an admin password from the env file. A separate `prometheus.prod.yml` scrapes `server:8080`, since the dev file targets the host.
- **Release workflow builds natively per OS**: Windows and Linux with cgo off, macOS arm64 and amd64 on one macOS runner with cgo on (the tray needs it). Archives get `SHA256SUMS`; a `v*` tag creates the release with `gh`, and the server image goes to GHCR. `workflow_dispatch` is a dry run that only uploads artifacts. Binaries are unsigned.

## Consequences

- Single VM, single point of failure; scaling out API servers works (stateless, Valkey fan-out) but is not set up.
- The restore path assumes the chunk store survived or was snapshotted.
- Unsigned client binaries trigger SmartScreen and Gatekeeper warnings until signing is set up.
