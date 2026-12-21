# CLAUDE.md — SyncVault conventions

The spec is `docs/requirements.md`. Read it before changing anything; the Checkpoints section sets the build order.

## Working agreement

1. One checkpoint at a time, each in its own worktree and branch: `git worktree add ../syncvault-cpN -b cpN-<slug>`. Work and test only there. Never commit directly to `main` (CP0's scaffold was the one exception).
2. Write tests with the code. A checkpoint is done only when every acceptance box passes and `make test lint` is green.
3. Shared logic (chunking, hashing, Merkle, protocol types, crypto) lives only in `pkg/`. Never duplicate it in `server/` or `client/`.
4. Do not change the data model, sync protocol or API contract without proposing it first. Once agreed, write an ADR in `docs/adr/` and update `docs/requirements.md`.
5. Small commits using Conventional Commits: `feat(sync): …`, `fix(client): …`, `chore(ci): …`.
6. No secrets in the repo. Every new setting goes into `.env.example` with a comment; the real `.env` is git-ignored.
7. Prefer the standard library and the libraries named in the spec. Ask before adding any new dependency, and only add open-source ones.
8. At the end of a checkpoint: append an entry to `docs/progress.md` (what was built, decisions, known gaps, benchmark numbers), update `README.md`, merge to `main`, tag `cpN`, then `git worktree remove ../syncvault-cpN`.
9. When something is ambiguous, pick the simplest option that keeps the sync-protocol invariants true, and record the choice in `docs/progress.md`.

## Layout

Go workspace (`go.work`) with modules `pkg`, `server`, `client` and `sim`, plus the React app in `web/` and the dev stack in `deploy/`. From the repo root, `./pkg/...` patterns work but `./...` does not (the root is not a module).

## Commands

| Command | Does |
| --- | --- |
| `make dev` / `make dev-down` | Start / stop Postgres, SeaweedFS, Valkey, Prometheus, Grafana (creates `.env` from `.env.example`) |
| `make server` | API on :8080 with hot reload (`go tool air`, pinned in `server/go.mod`) |
| `make web` | Vite on :5173 |
| `make test` | `go test -race` over all modules. Integration tests start Postgres and Valkey with testcontainers, so Docker must be running |
| `make lint` | golangci-lint per module, buf lint, ESLint, Prettier check |
| `make proto` | Regenerate code from `pkg/proto` with buf |
| `make sqlc` | Regenerate `server/internal/db` from `server/queries` (sqlc Docker image) |
| `make e2e` | Playwright tests (Chromium, desktop and phone viewports); needs `make dev` and `make server` running |
| `make build` | Server, client for Windows/macOS/Linux, web build (macOS is not a release target) |
| `make sim SEED=<n>` / `make bench` | Simulator replay / benchmarks |

Ports: API 8080, web 5173, Postgres 5432, SeaweedFS S3 8333 / master 9333, Valkey 6379, Prometheus 9090, Grafana 3000.

## CI without GitHub Actions

GitHub-hosted Actions are not used (billing). Run the same workflows locally with [act](https://github.com/nektos/act) (MIT; `C:\Users\shrey\tools\act\act.exe`) against Docker Desktop, one job at a time to spare memory:
`DOCKER_HOST=npipe:////./pipe/dockerDesktopLinuxEngine act push -j <proto|web|wasm|go|e2e|client> -P ubuntu-latest=catthehacker/ubuntu:act-latest`.
act runs only the Linux jobs; the Windows client job is `go test ./client/...` plus a cgo build on this machine. Under act the `go` job skips its sqlc check (sqlc's container cannot mount act's copy of the repo); run `make sqlc` and `git diff --exit-code server/internal/db` on the host instead. A PR merges when these pass locally.

## Code generation

- Protos live in `pkg/proto/syncvault/v1/`. Run `make proto` after editing, and commit the output; CI fails if it is stale and runs `buf breaking` on PRs.
- Go output goes to `pkg/proto/gen/`. The protoc-gen-go and protoc-gen-connect-go plugins are `tool` directives in `pkg/go.mod`.
- TS output goes to `web/src/gen/`, not `pkg/proto/`, so it resolves `@bufbuild/protobuf` from `web/node_modules`. buf and protoc-gen-es are web devDependencies.
- SQL lives in `server/queries/*.sql`; `make sqlc` writes `server/internal/db`. Commit the output, since CI fails if it is stale. Migrations are goose files in `server/migrations/`, embedded and run on server startup.
- Generated files are never hand-edited.

## Settings

All settings are environment variables listed in `.env.example`. CP1 added `JWT_SECRET` (at least 32 bytes) and `WEB_ORIGIN` (the web app origin; the WebAuthn RP ID is its hostname).

## Production

`deploy/docker-compose.prod.yml` with `.env.prod` (see `.env.prod.example`); runbook in `docs/operations.md`. Local test: `DOMAIN=localhost TLS_MODE=internal HTTPS_PORT=8443`, then `E2E_BASE_URL=https://localhost:8443 npx playwright test` in `web/`. `sh deploy/test-backup.sh` checks backup and restore.

## Known unverified

- Passkeys in Safari: only Chromium is covered by Playwright. macOS is not a target (user, 2026-12-18), but iPhone Safari users of the web app remain unverified.

## Windows notes

- Run MSYS2's GNU make (`C:\msys64\usr\bin\make.exe`) from PowerShell or an MSYS2 shell, with `C:\msys64\usr\bin` on PATH. Not from Git Bash: the two msys runtimes clash, TMP/TEMP vanish, and Go fails with `mkdir C:\WINDOWS\go-build…: Access is denied`.
- `-race` needs cgo: `CGO_ENABLED=1` and gcc on PATH (MSYS2 `ucrt64/bin`).
- TypeScript is pinned to 6.0 because typescript-eslint does not yet support TS 7.
