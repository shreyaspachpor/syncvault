# ADR 0002: Passkey storage and passkey-first sign-up

- Status: Accepted
- Date: 2026-12-06

## Context

CP1 adds passkey login (go-webauthn) with "passkey first, password fallback" sign-up. The data model in `docs/requirements.md` had no place for WebAuthn credentials or for the state of a ceremony between its Begin and Finish RPCs, and it assumed every user has a password.

## Decision

- **New table `passkeys`:** `id`, `user_id`, `credential_id` (bytea, unique), `public_key`, `sign_count`, `transports` (text[]), `aaguid`, `backup_eligible`, `backup_state`, `attestation_type`, `name`, `created_at`, `last_used_at`. The backup flags and attestation type are kept because go-webauthn validates them on every login.
- **New table `webauthn_challenges`:** `id`, `user_id` (null during sign-up and discoverable login), `session` (jsonb), `expires_at`, `created_at`. It holds in-flight ceremony state in Postgres. Each challenge is single-use (deleted when consumed), expires after 5 minutes, and expired rows are purged lazily. Ceremonies therefore need no Valkey.
- **`users.password_hash` is nullable**, so a passkey-only account is possible.
- **User handle:** a uuidv7 user id is allocated at Begin and becomes both the new user's `id` and their WebAuthn user handle.
- **Ceremony options:** resident keys and user verification are required; attestation is `none`.
- **No account enumeration:** an unknown email on `BeginPasskeyLogin` gets discoverable-credential options, the same as an empty email.

## Consequences

- Passkey sign-up creates the user, root namespace and device only at `FinishPasskeyRegistration`, so abandoned ceremonies leave no orphan users.
- Code that checks passwords must handle a null `password_hash`: password login fails for passkey-only accounts, with the same error as a wrong password.
- Challenge rows live briefly in Postgres; the lazy purge keeps the table small without a background job.
