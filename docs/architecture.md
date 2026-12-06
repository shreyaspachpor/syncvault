# Architecture

The full design is in [requirements.md](requirements.md):

- **System architecture**: components, request paths (upload, notify, pull, public link) and deployment shapes.
- **Data model**: PostgreSQL tables, object storage layout, Valkey keys.
- **Sync protocol and core algorithms**: chunking, commit, conflicts, change log, Merkle resync, GC.
- **API specification**: ConnectRPC services and plain HTTP routes.

In short, clients send metadata and small RPCs to stateless Go API servers behind Caddy. Chunk bytes go straight between devices and SeaweedFS through presigned URLs. Postgres is the source of truth, and Valkey fans change notifications out between server instances.

## Current state (CP0)

| Component | Where | State |
| --- | --- | --- |
| API server | `server/cmd/server` | `/healthz`, `/readyz` only |
| Protocol | `pkg/proto/syncvault/v1` | Error reasons only; services arrive with their checkpoints |
| Desktop client | `client/cmd/syncvault` | Stub CLI |
| Simulator | `sim/` | Empty package (CP7) |
| Web app | `web/` | Vite + React + Tailwind shell |
| Dev stack | `deploy/docker-compose.yml` | Postgres, SeaweedFS, Valkey, Prometheus, Grafana |

Decision records are in [adr/](adr/).
