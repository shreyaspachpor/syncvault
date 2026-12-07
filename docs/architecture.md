# Architecture

The full design is in [requirements.md](requirements.md):

- **System architecture**: components, request paths (upload, notify, pull, public link) and deployment shapes.
- **Data model**: PostgreSQL tables, object storage layout, Valkey keys.
- **Sync protocol and core algorithms**: chunking, commit, conflicts, change log, Merkle resync, GC.
- **API specification**: ConnectRPC services and plain HTTP routes.

In short, clients send metadata and small RPCs to stateless Go API servers behind Caddy. Chunk bytes go straight between devices and SeaweedFS through presigned URLs. Postgres is the source of truth, and Valkey fans change notifications out between server instances.

## Current state (CP7)

| Component      | Where                         | State                                                                        |
| -------------- | ----------------------------- | ---------------------------------------------------------------------------- |
| API server     | `server/cmd/server`           | Auth, devices, files, chunked uploads, versions, trash, change log, realtime |
| Protocol       | `pkg/proto/syncvault/v1`      | Auth, Device, File, Upload and Sync services                                 |
| Shared logic   | `pkg/`                        | Chunking, hashing, compression, Merkle, file names                           |
| Desktop client | `client/cmd/syncvault`        | CLI, daemon and tray over the sync engine in `client/syncengine`             |
| Server model   | `client/syncengine/memserver` | In-memory server with the sync semantics, for engine tests and the simulator |
| Simulator      | `sim/`                        | Real engine, 3–5 devices, faults, invariants; `make sim SEED=<n>` replays    |
| Web app        | `web/`                        | Drive, uploads, versions, trash, live updates, device linking                |
| Dev stack      | `deploy/docker-compose.yml`   | Postgres, SeaweedFS, Valkey, Prometheus, Grafana                             |

Decision records are in [adr/](adr/).
