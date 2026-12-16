# SyncVault

A self-hosted, multi-user file sync service. A desktop app keeps a folder in sync across your devices, and a web app (installable on a phone) lets you browse, share and restore files. Only changed chunks travel over the network, identical chunks are stored once, and every edit is kept as a version.

Go server and desktop client, React web app, PostgreSQL, SeaweedFS (S3 API) and Valkey.

## Status

**CP11 done: end-to-end encrypted vaults** (built on CP8's sharing; garbage collection and observability, CP9, are tracked separately). Accounts and devices, a web drive with chunked delta uploads, versions and trash, live updates, a desktop client that keeps a folder in sync, every conflict rule from the spec, rename/move detection, a seeded multi-device simulator (`make sim SEED=<n>` replays one), shared folders with viewer and editor roles on web and desktop, public links with password, expiry and download limits, and per-account storage quotas, and encrypted vaults the server cannot read (passphrase and recovery key, keyed chunk IDs, sealed vault keys for members; names and sizes stay visible, see [ADR 0010](docs/adr/0010-e2ee-vaults.md)). See the [progress log](docs/progress.md) for details and benchmarks.

## Run it locally

Requirements: Go (version in `go.work`), Node 22+, Docker, GNU make (on Windows, MSYS2's `make.exe` run from PowerShell with `C:\msys64\usr\bin` on PATH; see [CLAUDE.md](CLAUDE.md#windows-notes)).

```sh
npm --prefix web ci    # web deps, including buf for codegen
make dev               # Postgres, SeaweedFS, Valkey, Prometheus, Grafana (creates .env)
make server            # API on http://localhost:8080 with hot reload
make web               # web app on http://localhost:5173
```

Check it: `curl localhost:8080/healthz` and `curl localhost:8080/readyz`.

End-to-end tests: with `make dev` and `make server` running, install the browser once (`npx --prefix web playwright install chromium`), then run `make e2e`.

Desktop client: `go build -o bin/ ./client/cmd/syncvault`, then `bin/syncvault login --server http://localhost:5173` (opens the browser to link the computer) and `bin/syncvault start`. It syncs `~/SyncVault`; `syncvault status`, `pause`, `resume`, `conflicts` and `logout` talk to the running daemon.

Other targets: `make test` (needs Docker), `make lint`, `make proto`, `make sqlc`, `make build`, `make sim`, `make bench`. Run `make help` for the list.

## Docs

- [Requirements and design](docs/requirements.md)
- [Architecture](docs/architecture.md)
- [Decision records](docs/adr/)
- [Progress log](docs/progress.md)
- [Contributor conventions](CLAUDE.md)
