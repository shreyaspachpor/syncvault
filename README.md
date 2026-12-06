# SyncVault

A self-hosted, multi-user file sync service. A desktop app keeps a folder in sync across your devices, and a web app (installable on a phone) lets you browse, share and restore files. Only changed chunks travel over the network, identical chunks are stored once, and every edit is kept as a version.

Go server and desktop client, React web app, PostgreSQL, SeaweedFS (S3 API) and Valkey.

## Status

**CP1 in progress: accounts, sessions and devices.** Sign-up and login with a password or a passkey, rotating refresh tokens, and device management. CP0 (scaffold and dev environment) is done; features arrive checkpoint by checkpoint (see [progress](docs/progress.md)). Benchmarks will be published here once `make bench` measures them (CP3 and CP9).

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

Other targets: `make test` (needs Docker), `make lint`, `make proto`, `make sqlc`, `make build`, `make sim`, `make bench`. Run `make help` for the list.

## Docs

- [Requirements and design](docs/requirements.md)
- [Architecture](docs/architecture.md)
- [Decision records](docs/adr/)
- [Progress log](docs/progress.md)
- [Contributor conventions](CLAUDE.md)
