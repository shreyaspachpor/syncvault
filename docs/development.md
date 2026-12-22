# Development

## Run it locally

Requirements: Go (version in `go.work`), Node 22+, Docker, GNU make (on Windows, MSYS2's `make.exe` run from PowerShell with `C:\msys64\usr\bin` on PATH; see [CLAUDE.md](../CLAUDE.md#windows-notes)).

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

Real numbers from `make bench` (details in [docs/bench/results.md](bench/results.md)) and `make load`, on a 12th Gen Intel i7-1260P laptop (16 logical CPUs), not the 2 vCPU VM the targets name.

| Measure | Target | Result |
| --- | --- | --- |
| Delta sync: overwrite 1 MiB inside a 500 MiB file | under 5 MiB uploaded | 2.48 MiB (insert 2.21 MiB, delete 4.63 MiB) |
| Chunking, FastCDC + BLAKE3, one core | at least 500 MiB/s | 865 MiB/s |
| Dedup, four versions of a 500 MiB file | reported | 3.93x |
| Compression, text sources (zstd) / random data | reported | 4.30x / 1.00x (stored raw) |
| Metadata RPCs at 200 req/s (k6, 60 s, 12,000 requests) | p95 under 100 ms | p95 12.8 ms, p99 19.1 ms, 0 errors |

A rerun on 2026-12-21 on a GitHub Actions runner (4 CPUs, AMD EPYC 9V45) gave the same delta-sync and dedup figures, 4.28x compression, 1,543 MiB/s chunking and a p95 of 1.65 ms at 200 req/s with 0 errors. In both load tests k6 ran on the same machine as the server and sent read-only requests; the live demo has not been load-tested.

`make load` needs the k6 binary and a running `make server`; Grafana's SyncVault dashboard (`deploy/grafana/dashboards/`) loads automatically with `make dev`, fed by the API's `/metrics`.
