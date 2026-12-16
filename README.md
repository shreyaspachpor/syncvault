# SyncVault

A self-hosted, multi-user file sync service. A desktop app keeps a folder in sync across your devices, and a web app (installable on a phone) lets you browse, share and restore files. Only changed chunks travel over the network, identical chunks are stored once, and every edit is kept as a version.

Go server and desktop client, React web app, PostgreSQL, SeaweedFS (S3 API) and Valkey.

## Demo

![Sign up, upload a file, share it with a password-protected public link](docs/media/demo.gif)

Live demo: _link goes here once it is deployed (see [Deploy it](#deploy-it))._

## Status

**CP10 done: cloud deployment, backups and releases (the live domain is the one step left to you).** Accounts and devices, a web drive with chunked delta uploads, versions and trash, live updates, a desktop client that keeps a folder in sync, every conflict rule from the spec, rename/move detection, a seeded multi-device simulator (`make sim SEED=<n>` replays one), shared folders, public links and quotas, a one-command production stack with HTTPS, nightly Postgres backups with a tested restore, and a release workflow for the desktop client. See the [progress log](docs/progress.md) for details.

## Architecture

```mermaid
flowchart LR
  subgraph Devices
    D[Desktop client<br/>Go, watches a folder]
    W[Web app / PWA<br/>React, WASM chunker]
  end
  D & W -- "Connect RPC<br/>metadata" --> C[Caddy<br/>HTTPS, reverse proxy]
  C --> A[API server<br/>Go, stateless]
  A --> P[(PostgreSQL<br/>metadata, change log)]
  A <--> V[(Valkey<br/>pub/sub, rate limits)]
  A -- "presigned URLs" --> D & W
  D & W -. "chunk bytes<br/>PUT / GET" .-> C
  C -.-> S[(SeaweedFS<br/>S3 API, chunks)]
  A --> S
  PR[Prometheus] --> A
  G[Grafana] --> PR
  B[Backup sidecar<br/>pg_dump nightly] --> P
```

Clients send only metadata to the API; chunk bytes go straight to the object store through short-lived presigned URLs that Caddy forwards. Details in [the spec](docs/requirements.md#system-architecture).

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

## Deploy it

Everything runs on one VM from [`deploy/docker-compose.prod.yml`](deploy/docker-compose.prod.yml): Caddy (automatic HTTPS), the API, the web app, Postgres, SeaweedFS, Valkey, Prometheus, Grafana and a backup sidecar. You need Docker with Compose on the VM and a domain.

1. Point your domain's A record at the VM (ports 80 and 443 open).
2. Copy [`.env.prod.example`](.env.prod.example) to `.env.prod` and fill in the `CHANGE` values (and `DOMAIN`, `WEB_ORIGIN`).
3. Run `docker compose -f deploy/docker-compose.prod.yml --env-file .env.prod up -d --build --wait`.

Backups, restore, upgrades and secret rotation: [docs/operations.md](docs/operations.md). Desktop client binaries for Windows, macOS and Linux are attached to each [release](../../releases) (pushed `v*` tags run [the release workflow](.github/workflows/release.yml)); they are unsigned, so expect an OS warning on first run.

## Benchmarks

<!-- BENCHMARKS: the coordinator fills this from CP9's `make bench` numbers. -->

_Numbers from `make bench` will be added here (delta sync, dedup and compression ratios, chunking throughput). Earlier measurements are in [docs/bench/results.md](docs/bench/results.md)._

## Design decisions

Each is a short [decision record](docs/adr/):

- [0001](docs/adr/0001-stack-choices.md) stack: Go, Connect RPC, Postgres, SeaweedFS, Valkey, React
- [0002](docs/adr/0002-passkey-storage.md) and [0003](docs/adr/0003-device-bound-sessions.md) passkeys and device-bound sessions
- [0005](docs/adr/0005-cp2-storage-and-file-api.md) presigned chunk transfer through a same-origin proxy
- [0006](docs/adr/0006-cp4-versions-trash-retention.md) versions, trash and retention
- [0007](docs/adr/0007-cp5-change-log-and-realtime.md) change log and live updates
- [0008](docs/adr/0008-cp8-sharing-links-quotas.md) sharing, public links and quotas
- [0011](docs/adr/0011-cp10-deployment.md) deployment, backups and releases

## Docs

- [Requirements and design](docs/requirements.md)
- [Architecture](docs/architecture.md)
- [Decision records](docs/adr/)
- [Operations: backup, restore, upgrade](docs/operations.md)
- [Progress log](docs/progress.md)
- [Contributor conventions](CLAUDE.md)
