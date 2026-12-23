# ADR 0013: Look-only demo sessions

- Status: Accepted (agreed with the user, 2026-12-23)

## Context

Visitors should be able to look around the real app without an account. A public server cannot let strangers upload files, make public links or delete the samples.

## Decision

- `DEMO_EMAIL` names an ordinary account; empty means no demo. `AuthService.StartDemo` returns a session for it without credentials, limited to 30 a minute per IP. `check_only` lets the web app find out whether to offer the demo.
- The access token carries a `demo` claim. The auth interceptor refuses every procedure for it with `PERMISSION_DENIED`, except a short list of reads. New procedures are refused until listed, and a test walks the whole API to check it.
- There is no refresh token or cookie. The web app calls `StartDemo` again when the 15-minute token expires. After the demo is switched off, open sessions end within 15 minutes.
- All visitors share one device row, "Demo visitors", so visits add no rows.
- The limit belongs to the session, not the account: signing in to the demo account with its password still allows changes, which is how the samples are kept up to date.

## Consequences

Everything in the demo account is public, including its email address, device names and the people its folders are shared with. Keep only sample data in it.
