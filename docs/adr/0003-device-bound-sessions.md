# ADR 0003: Device-bound sessions

- Status: Accepted
- Date: 2026-12-06

## Context

Every JWT carries a `device_id`, and revoking a device must kill its tokens and streams. The spec names the auth and device RPCs but not how a sign-in becomes a device, how web clients hold refresh tokens, or how fast revocation takes effect.

## Decision

- **Every session is bound to a device row.** `Register`, `Login` and `FinishPasskeyLogin` take a `DeviceInfo`. An optional existing `device_id` is reused when it belongs to the user and is not revoked; otherwise a new device is created.
- **`DeviceService.RegisterDevice`** lets a signed-in session mint a token pair for a new device. The desktop client's browser login uses it in CP6.
- **Access tokens:** JWT HS256, 15 minutes, claims `sub` = user ID and `did` = device ID.
- **Refresh tokens:** 32 random bytes, stored as SHA-256, valid for 30 days, rotated on every `Refresh`. Presenting an already-rotated token revokes its whole family (reuse detection).
- **Web sessions** (`platform` = `web`) get the refresh token only as the cookie `sv_refresh` (HttpOnly, Secure, SameSite=Strict, `Path=/syncvault.v1.AuthService/`). The response body's `refresh_token` is then empty. The web app serializes refreshes across tabs with the Web Locks API, so two tabs never present the same token and trip reuse detection.
- **Immediate revocation:** every authenticated request checks the device's `revoked_at`. This costs one indexed lookup per request. `last_seen_at` is updated at most once a minute.
- **No CORS:** the web app is served from the API's origin, through the Vite proxy in dev and Caddy in prod.
- **`idempotency_key`:** the auth and device RPCs in CP1 are either naturally idempotent (rename, revoke) or issue sessions, where replaying tokens is undesirable. The idempotency-key mechanism arrives with `FileService` and `UploadService` in CP2.

## Consequences

- Revoking a device locks it out at once instead of after up to 15 minutes, at the cost of a database read per request.
- JavaScript never sees a web refresh token, and SameSite=Strict plus same-origin JSON POSTs block CSRF on `Refresh`.
- All API instances share `JWT_SECRET`; rotating it signs every user out.
