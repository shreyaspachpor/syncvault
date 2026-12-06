# ADR 0004: CP1 dependencies

- Status: Accepted
- Date: 2026-12-06

## Context

CP1 needs JWTs, login rate limiting, passkeys, migrations, typed SQL and integration tests. The spec names most of the libraries but not a JWT library or a Valkey client, and ADR 0001 deferred the Valkey client to CP5.

## Decision

- **`github.com/golang-jwt/jwt/v5`** (MIT) signs and verifies JWTs, rather than hand-rolled HMAC code.
- **`github.com/valkey-io/valkey-go`** (Apache-2.0, the official client) is adopted in CP1, earlier than CP5, so login rate limiting ships now: 5 per minute per IP and per email, as a fixed window (`INCR` + `EXPIRE`) on `rl:ip:{ip}:login` and `rl:email:{email}:login`. It replaces CP0's raw RESP `PING` in `/readyz`. **This supersedes the "Valkey client deferred to CP5" point in ADR 0001.**
- These libraries, named in the spec, are added in CP1:
  - `go-webauthn/webauthn` for passkeys
  - `pressly/goose` for migrations
  - `sqlc` for typed queries, run through its Docker image because its Postgres parser needs cgo, which is awkward on Windows
  - `testcontainers-go` for integration tests

## Consequences

- A fixed window allows up to twice the limit across a window boundary. That is acceptable for login, and a token bucket can replace it later without changing keys.
- Regenerating sqlc code needs Docker, which the dev stack requires anyway.
- CP5's pub/sub builds on the same Valkey client.
