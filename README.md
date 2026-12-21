# SyncVault

A self-hosted, multi-user file sync service. A desktop app keeps a folder in sync across your devices, and a web app, which also works in a phone browser, lets you browse, share and restore files. Only changed chunks travel over the network, identical chunks are stored once, and every edit is kept as a version.

Go server and desktop client, React web app, PostgreSQL, SeaweedFS (S3 API) and Valkey.

## Demo

![Sign up, upload a file, share it with a password-protected public link](docs/media/demo.gif)

**Live demo: [vaultzen.duckdns.org](https://vaultzen.duckdns.org)**, running on one small AWS server. It is a demo, so please don't store anything important there.

## Status

**All checkpoints, CP0 to CP11, are done, and the [demo](https://vaultzen.duckdns.org) is live.** Accounts with passkeys and devices, a web drive with chunked delta uploads, versions and trash, live updates, a desktop client that keeps a folder in sync, every conflict rule from the spec, rename/move detection, a seeded multi-device simulator (`make sim SEED=<n>` replays one), shared folders with viewer and editor roles on web and desktop, public links with password, expiry and download limits, per-account storage quotas, chunk garbage collection with a scrubber, Prometheus metrics with a Grafana dashboard, a production stack with Caddy, HTTPS and nightly database backups, a release workflow for the Windows and Linux client, and end-to-end encrypted vaults the server cannot read (see [ADR 0010](docs/adr/0010-e2ee-vaults.md)). See the [progress log](docs/progress.md) for details, decisions to review and known gaps.

## Architecture

```mermaid
flowchart LR
  subgraph Devices
    D[Desktop client<br/>Go, watches a folder]
    W[Web app<br/>React, WASM chunker]
  end
  D & W -- "Connect RPC<br/>metadata" --> C[Caddy<br/>HTTPS, reverse proxy]
  C --> A[API server<br/>Go, stateless]
  A --> P[(PostgreSQL<br/>metadata, change log)]
  A <--> V[(Valkey<br/>pub/sub, rate limits)]
  A -- "presigned URLs" --> D & W
  D & W -. "chunk bytes<br/>PUT / GET" .-> C
  C -.-> S[(SeaweedFS<br/>S3 API, chunks)]
  A --> S
  PR[Prometheus<br/>optional] --> A
  G[Grafana<br/>optional] --> PR
  B[Backup sidecar<br/>nightly database dump] --> P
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

Other targets: `make test` (needs Docker), `make lint`, `make proto`, `make sqlc`, `make build`, `make sim`, `make bench`, `make load`. Run `make help` for the list.

## Benchmarks

Real numbers from `make bench` (details in [docs/bench/results.md](docs/bench/results.md)) and `make load`, on a 12th Gen Intel i7-1260P laptop (16 logical CPUs), not the 2 vCPU VM the targets name.

| Measure | Target | Result |
| --- | --- | --- |
| Delta sync: overwrite 1 MiB inside a 500 MiB file | under 5 MiB uploaded | 2.48 MiB (insert 2.21 MiB, delete 4.63 MiB) |
| Chunking, FastCDC + BLAKE3, one core | at least 500 MiB/s | 865 MiB/s |
| Dedup, four versions of a 500 MiB file | reported | 3.93x |
| Compression, text sources (zstd) / random data | reported | 4.30x / 1.00x (stored raw) |
| Metadata RPCs at 200 req/s (k6, 60 s, 12,000 requests) | p95 under 100 ms | p95 12.8 ms, p99 19.1 ms, 0 errors |

A rerun on 2026-12-21 on a GitHub Actions runner (4 CPUs, AMD EPYC 9V45) gave the same delta-sync and dedup figures, 4.28x compression, 1,543 MiB/s chunking and a p95 of 1.65 ms at 200 req/s with 0 errors. In both load tests k6 ran on the same machine as the server and sent read-only requests; the live demo has not been load-tested.

`make load` needs the k6 binary and a running `make server`; Grafana's SyncVault dashboard (`deploy/grafana/dashboards/`) loads automatically with `make dev`, fed by the API's `/metrics`.

## Deploy it

Everything runs on one VM from [`deploy/docker-compose.prod.yml`](deploy/docker-compose.prod.yml): Caddy (automatic HTTPS), the API, the web app, Postgres, SeaweedFS, Valkey and a backup sidecar, plus Prometheus and Grafana if you want them. You need Docker with Compose on the VM and a domain.

1. Point your domain's A record at the VM (ports 80 and 443 open).
2. Copy [`.env.prod.example`](.env.prod.example) to `.env.prod` and fill in the `CHANGE` values (and `DOMAIN`, `WEB_ORIGIN`).
3. Run `docker compose -f deploy/docker-compose.prod.yml --env-file .env.prod up -d --build --wait`. To leave out Prometheus and Grafana, as the live demo does, add `caddy backup` at the end.

The backup sidecar dumps the database every night and keeps the dumps on the same server, unless you set an S3 bucket for copies. File contents are not backed up. Backups, restore, upgrades and secret rotation: [docs/operations.md](docs/operations.md).

There is no published release yet, so build the desktop client from source (see [Run it locally](#run-it-locally)). Pushing a `v*` tag runs [the release workflow](.github/workflows/release.yml), which builds unsigned Windows and Linux binaries.

## Design decisions

Each is a short [decision record](docs/adr/):

- [0001](docs/adr/0001-stack-choices.md) stack: Go, Connect RPC, Postgres, SeaweedFS, Valkey, React
- [0002](docs/adr/0002-passkey-storage.md) and [0003](docs/adr/0003-device-bound-sessions.md) passkeys and device-bound sessions
- [0005](docs/adr/0005-cp2-storage-and-file-api.md) presigned chunk transfer through a same-origin proxy
- [0006](docs/adr/0006-cp4-versions-trash-retention.md) versions, trash and retention
- [0007](docs/adr/0007-cp5-change-log-and-realtime.md) change log and live updates
- [0008](docs/adr/0008-cp8-sharing-links-quotas.md) sharing, public links and quotas
- [0009](docs/adr/0009-cp9-gc-and-observability.md) chunk garbage collection and observability
- [0010](docs/adr/0010-e2ee-vaults.md) end-to-end encrypted vaults and their dedup trade-off
- [0011](docs/adr/0011-cp10-deployment.md) deployment, backups and releases
- [0012](docs/adr/0012-vault-key-rotation.md) vault key rotation (epochs, lazy re-encryption)

## Docs

- [Requirements and design](docs/requirements.md)
- [Architecture](docs/architecture.md)
- [Decision records](docs/adr/)
- [Operations: backup, restore, upgrade](docs/operations.md)
- [Progress log](docs/progress.md)
- [Contributor conventions](CLAUDE.md)
