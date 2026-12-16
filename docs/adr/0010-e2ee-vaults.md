# ADR 0010: End-to-end encrypted vaults and their dedup trade-off

- Status: Accepted (made autonomously while the user was away; listed for their review)
- Date: 2026-12-16

## Context

The spec's "End-to-end encryption (opt-in vaults)" fixes the shape: a vault is a namespace marked `encrypted`; each user has an X25519 key pair whose private half is wrapped by an Argon2id-derived key; each vault has a random 256-bit key sealed to every member; chunks are XChaCha20-Poly1305 with BLAKE3-keyed IDs; a recovery key exists. It leaves open the wire details, how clients agree on bytes, what the server may still learn, and how this meets sharing, links, moves and compression. This ADR fills those gaps.

## Decision

### Keys

- **Primitives** live only in `pkg/crypto` (Go) and are matched byte for byte by libsodium on the web: `crypto_pwhash` (Argon2id, parallelism 1), `crypto_box_seal`, `crypto_aead_xchacha20poly1305_ietf`. `pkg/crypto/testdata/*.json` pin the formats; `web/src/crypto/interop.test.mjs` and the Playwright vault spec check the browser against them.
- **Passphrase wrapping.** Argon2id with 64 MiB, 3 passes by default (libsodium's "moderate" 256 MiB is too heavy for phone browsers), a 16-byte salt and the parameters stored as JSON next to the wrapped key so they can be raised later. The derived key seals the private key with the associated data `syncvault/v1/private-key`.
- **Recovery key.** 32 random bytes plus a 2-byte BLAKE3 checksum, base32 in dashed groups of four. It seals a second copy of the private key (`user_keys.recovery_encrypted_private_key`). It is generated and shown once, on the client, and never sent anywhere. Typing it into "unlock" works in place of the passphrase; `ChangePassphrase` then re-wraps the same private key under a new passphrase. The UI and CLI say plainly that losing both means the data cannot be recovered.
- **Vault key.** Random 32 bytes, sealed to each member's public key into `namespace_keys`. A new vault is a `shared` namespace with `encrypted = true`, and its mount folder sits at the top of the owner's root exactly like a share's mount (ADR 0008), so listing, renaming, change streams and one-engine-per-mount on the desktop all work unchanged.
- **No key rotation.** The vault key never changes. Removing a member deletes their `namespace_keys` row and their access to the API and bucket URLs, but cannot take back a key they already decrypted. Rotating means creating a new vault and moving the files by hand. This is the usual limit of a design without a re-encryption service, and the UI says so when sharing.

### Chunks

- **ID** = BLAKE3 keyed with the vault key over the plaintext chunk (`crypto.ChunkID`, `hashing.Keyed`). The server stores and compares IDs as opaque 64-hex strings, so `chunks`, `version_chunks` and the upload protocol are unchanged.
- **Ciphertext** = `nonce(24) || XChaCha20-Poly1305(plaintext) || tag(16)`, with the namespace ID as associated data, so ciphertext cannot be replayed into another vault. A vault chunk is stored at `plaintext size + 40` bytes.
- **Synthetic nonce.** The spec says "a random nonce". A random nonce breaks a property the clients rely on: `StartUpload` carries the SHA-256 of the stored bytes, and clients re-encode a chunk later to upload it (both the Go engine and the browser avoid keeping every encoded chunk). So the nonce is `BLAKE3-keyed(vault key, "syncvault/v1/chunk-nonce\0" || namespace ID || chunk ID)[:24]` (`crypto.SealChunk`). It is a PRF of the chunk's content under the vault key: equal plaintext in one vault gives equal ciphertext, which the chunk ID already reveals, and distinct plaintexts get distinct nonces except with negligible probability. Decryption is standard, so nothing else changes. `EncryptChunk` (random nonce) stays for other uses.
- **No compression.** Vault chunks are stored `raw`. Compressing before encrypting leaks information through sizes (the usual CRIME-style concern) and compressing after is pointless, so the cost is the lost space saving. The server enforces `encoding = raw` and `stored_size = size + 40` for encrypted namespaces at `StartUpload`; that is all it can check.
- **Verification.** The server never decompresses or hashes chunk contents for any namespace (only the planned scrubber would). It must skip encrypted namespaces, because it cannot recompute a keyed hash. Clients verify instead: after decrypting, the keyed ID must match the plan's hash, and the whole file's `content_hash` is checked as before.

### Dedup trade-off

Dedup works inside one vault: the same plaintext chunk has the same ID and ciphertext, so a second upload of it sends nothing (tested). It does not work **across vaults, across users, or between a vault and normal storage**: each vault key yields different IDs for the same bytes, so the same photo in two vaults is stored twice and counted twice against quotas. That is the price of the server learning nothing about plaintext equality across vaults. Within a vault the server can still see which files share chunks and how large chunks are, the "equality leak" of any convergent scheme restricted to one key.

### What the server still sees

File and folder names, the tree shape, sizes (to within the encryption overhead), version history and timestamps, who is a member, and the equality pattern of chunks within a vault. Names stay readable on purpose: search, conflict names, the change log and the Merkle resync all use them. Encrypting names is a stretch goal and would need a name-matching scheme for the case-insensitive uniqueness rule.

### Threat model

- **Protected:** contents of vault files against a server operator or anyone with the database and the bucket (a test scans every table and every object for known plaintext and for plaintext chunk hashes), and against a network observer.
- **Not protected:** metadata (above); a malicious server that serves a client a wrong public key when a vault is shared (no key transparency or fingerprint check yet); a malicious or compromised client or browser; a member who copies the key; weak passphrases (Argon2id slows guessing, nothing more); traffic analysis by chunk size and count.
- **Web specifics:** while unlocked the private key is in the tab's `sessionStorage` (so a reload keeps working) and is wiped on sign-out or "Lock now". Script injection into the web origin could read it; the strict CSP and same-origin-only loading are the mitigation. Desktop keeps the unlocked key in the OS keychain.

### Contract and data model

- New `KeyService` (`pkg/proto/syncvault/v1/key.proto`): `SetupKeys`, `GetMyKeys`, `ChangePassphrase`, `GetPublicKey`, `CreateVault`, `PutNamespaceKeys`, `GetNamespaceKey`. The spec listed the first and the last three; `ChangePassphrase` (recovery needs a way back to a passphrase) and `CreateVault` (a namespace and its key must be created together) are additions.
- `SharedFolder.encrypted`, `ErrorReason.KEYS_NOT_SET_UP`.
- Migration `00020_e2ee.sql`: `user_keys` (with `recovery_encrypted_private_key` added to the spec's columns) and `namespace_keys`. `namespaces.encrypted` already existed. The migration number skips ahead so a parallel checkpoint can take the numbers in between.
- **Sharing a vault:** `ShareFolder` is unchanged on the wire. The owner's client first fetches the invitee's public key (`GetPublicKey`), seals the vault key to it and stores it (`PutNamespaceKeys`, owner only). `ShareFolder` on an encrypted namespace then refuses any invitee without a `namespace_keys` row (`KEYS_NOT_SET_UP`), so a member can never be added without a key. `RemoveMember`/`LeaveShare` delete the key row.

### Refusals

- **Public links** on a vault or anything in it are refused (`FAILED_PRECONDITION`): the server cannot decrypt, and a link carrying the key in its URL fragment would need a different page design. A later checkpoint could add it.
- **Moves across namespaces** into or out of a vault are refused: the server cannot re-encrypt, and copying plaintext chunks into a vault (or vault chunks out) would break its invariants. Users upload instead.
- **Folders inside a vault** cannot be shared on their own (already the rule for shares), and a folder containing a vault cannot be shared (it contains a mount).
- Chunks in a vault must be raw and sized `plaintext + 40`.

### Clients

- **Go engine** (`client/syncengine/vault.go`): `Config.Vault` switches chunk IDs, encoding and verification; the `Syncer` starts a mount's engine with the vault's key from `Deps.Vaults` and reports a locked vault in `Status().Errors` and retries each minute. `syncvault keys setup|unlock|lock|passphrase` and `syncvault vault create|share` use `client/internal/vault`.
- **Web:** the chunker WASM gains `hash_keyed`; the upload worker hashes with the key and encrypts; downloads decrypt and verify. libsodium (sumo, for Argon2id) is loaded on first use and moved from a dev to a runtime dependency.
- **Simulator:** every even seed runs a vault: devices get the vault key sealed to a per-device key pair, and the in-memory server enforces the vault upload rules and checks that every stored chunk is valid ciphertext named by its keyed ID. The run also asserts no stored chunk contains any plaintext.

## Consequences

- Vault users give up server-side search of contents, previews, public links, compression, cross-vault dedup and server-assisted recovery.
- The server stays simple: it checks sizes and membership and never touches a key. The risk moves to clients, which is why the formats are pinned by shared vectors.
- Trashed or old versions of vault files stay readable with the same key; nothing about versions changes.
- Not done: key rotation, key fingerprints for verifying a recipient, encrypted names, vault public links, desktop UI for unlocking beyond the CLI.
