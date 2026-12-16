# SyncVault

A self-hosted, multi-user file sync service. A desktop app keeps a folder in sync across your devices, and a web app (installable on a phone) lets you browse, share and restore files. Only changed chunks travel over the network, identical chunks are stored once, and every edit is kept as a version.

Go server and desktop client, React web app, PostgreSQL, SeaweedFS (S3 API) and Valkey.

## Status

**CP9 and CP11 done: garbage collection, observability and end-to-end encrypted vaults.** Accounts and devices, a web drive with chunked delta uploads, versions and trash, live updates, a desktop client that keeps a folder in sync, every conflict rule from the spec, rename/move detection, a seeded multi-device simulator (`make sim SEED=<n>` replays one), shared folders with viewer and editor roles on web and desktop, public links with password, expiry and download limits, per-account storage quotas, chunk garbage collection with a scrubber, Prometheus metrics with a Grafana dashboard, a k6 load test, and encrypted vaults the server cannot read (passphrase and recovery key, keyed chunk IDs, sealed vault keys for members; names and sizes stay visible, see [ADR 0010](docs/adr/0010-e2ee-vaults.md)). Next: cloud deployment (CP10). See the [progress log](docs/progress.md) for details and benchmarks.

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

`make load` needs the k6 binary and a running `make server`; Grafana's SyncVault dashboard (`deploy/grafana/dashboards/`) loads automatically with `make dev`, fed by the API's `/metrics`.

## Docs

- [Requirements and design](docs/requirements.md)
- [Architecture](docs/architecture.md)
- [Decision records](docs/adr/)
- [Progress log](docs/progress.md)
- [Contributor conventions](CLAUDE.md)
