# ADR 0001: Technology stack

- Status: Accepted
- Date: 2026-12-06

## Context

SyncVault needs a server and a desktop client that share one chunking and sync library, a web app usable on phones, and a stack that runs locally with one command and on a single VM. Every component must be open source under an OSI-approved licence.

## Decision

We adopt the stack in `docs/requirements.md` ("Tech stack"):

- **Go** for the server, desktop client and simulator, in one Go workspace (`pkg`, `server`, `client`, `sim`). Shared logic lives only in `pkg`.
- **ConnectRPC + Protobuf**, generated with **buf**: typed Go handlers and a TypeScript client from one contract. **chi + net/http** hosts the handlers and the plain routes (`/healthz`, `/readyz`, `/metrics`, `/s/{token}`).
- **PostgreSQL 18** (pgx v5, sqlc, goose) for metadata, so a version commit is a single transaction.
- **SeaweedFS** through the S3 API (aws-sdk-go-v2) for chunks, behind a single `storage.Blob` interface. Garage or cloud S3 can be swapped in by config.
- **Valkey** for pub/sub fan-out and rate limits.
- **FastCDC** (own implementation), **BLAKE3** and per-chunk **zstd** for delta sync and dedup.
- **Passkeys** (go-webauthn) with an argon2id password fallback; JWT access tokens plus rotating refresh tokens.
- **React + TypeScript + Vite + Tailwind**, with TanStack Query and React Router as the pages need them. Builds as a PWA, with the chunker compiled to WASM by TinyGo.
- **Docker Compose** for dev and prod, **Caddy** for HTTPS, **Prometheus + Grafana** for metrics, **GitHub Actions** for CI.

## Consequences

- One language for server, client and simulator, so the deterministic simulator runs real engine code.
- **TypeScript is pinned to 6.0.** The Vite template ships TS 7, but typescript-eslint supports only `<6.1`, and the spec requires ESLint. Revisit when typescript-eslint supports TS 7.
- **The Vite template's oxlint was replaced** by ESLint + Prettier, as the spec requires.
- **Hot reload uses air** (`github.com/air-verse/air`, GPL-3.0), pinned as a `tool` directive in `server/go.mod`. It is a dev-only tool and is never linked into shipped binaries.
- **The Valkey client library is deferred to CP5**, when pub/sub needs one. Until then, `/readyz` checks Valkey with a raw RESP `PING` over TCP (stdlib only).
- **Generated TypeScript lives in `web/src/gen`**, not in `pkg/proto` as the layout sketch says, so it resolves `@bufbuild/protobuf` from `web/node_modules`. Generated Go stays in `pkg/proto/gen`.
- buf, protoc-gen-es and the Go protoc plugins are pinned in `web/package.json` and `pkg/go.mod`, so codegen needs no global installs.
