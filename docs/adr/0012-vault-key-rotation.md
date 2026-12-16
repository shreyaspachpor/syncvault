# ADR 0012: Vault key rotation (lazy, by epoch)

- Status: Accepted (made autonomously; listed for review)
- Date: 2026-12-16
- Amends: ADR 0010 ("No key rotation")

## Context

ADR 0010 left a vault's key fixed for life: removing a member deleted their `namespace_keys` row but a member who already held the key could still decrypt anything they could ever fetch as ciphertext. The goal here is forward secrecy for content added after a removal, without a re-encryption service (the server cannot decrypt, so any re-encryption would have to run on a client).

## Decision

### Epochs

- A vault has a **key epoch**, an integer starting at 1 (`namespaces.key_epoch`). Each epoch has its own random 256-bit key. `namespace_keys` is keyed by (`namespace_id`, `user_id`, `epoch`), so a member holds one sealed copy per epoch. Migration `00021_key_rotation.sql` adds `namespaces.key_epoch`, `namespace_keys.epoch` and `upload_sessions.key_epoch`; existing vaults are epoch 1.
- **Lazy rotation.** Old chunks are not re-encrypted. Files stay readable to every current member because members keep every epoch's key. A removed member keeps the keys they already had, so content that existed before the removal stays readable to them if they ever get the ciphertext. That is inherent to this design and accepted. What rotation buys is that content uploaded afterwards is encrypted under a key they never held.
- **Which key opens a chunk.** The chunk carries no epoch marker (the stored format stays `nonce || ciphertext || tag`, size + 40). A reader tries its keys newest first: the AEAD tag (with the namespace as associated data) identifies the right key, and the keyed chunk ID is then verified under it. A reader that has no key that fits fetches the keys again once (a rotation it has not heard of).
- **Dedup across epochs.** Chunk IDs are keyed with the vault key, so the same plaintext under a new epoch has a different ID and is stored again. A file unchanged since the rotation is not re-uploaded (clients only hash files whose mtime or size changed), but if it is touched and re-synced, it is stored once more under the new epoch. The old copy stays until normal retention and GC drop the old version. The quota and bucket cost of a rotation is therefore proportional to what gets edited afterwards, not to the vault size. A file's `content_hash` is the hash of its chunk IDs, so it also differs per epoch.

### Wire contract

- `RotateNamespaceKey(namespace_id, new_epoch, keys[])`: owner or editor. `new_epoch` must be the current epoch plus one. `keys` must hold one sealed 32-byte key (for `new_epoch`) for every current member and for nobody else; a missing or extra member is `FAILED_PRECONDITION`. A lost race (someone rotated first, or `new_epoch` is not current + 1) is `FAILED_PRECONDITION` with reason `STALE_KEY_EPOCH`. The epoch bump is a compare-and-set in the same transaction as the key inserts; the server never sees a plain key.
- `ListVaultMembers(namespace_id)`: any member. Returns the current epoch and each member's role and public key, which is what the rotating client seals to.
- `GetNamespaceKey` also returns `key_epoch` and `keys[]`, the caller's sealed copy of every epoch; `wrapped_key` stays the current epoch's key. It is `NOT_FOUND` for a vault member who has no key at the current epoch.
- `NamespaceKey` gains `epoch`. `PutNamespaceKeys` (owner only, used before inviting) takes an epoch per key, from 1 to the current epoch. A sharer seals every epoch's key to the invitee so they can read history. `ShareFolder` on a vault requires the invitee's key at the **current** epoch.
- `StartUploadRequest.key_epoch`: for a vault it must equal the current epoch, else `FAILED_PRECONDITION` / `STALE_KEY_EPOCH`. The epoch is stored on the upload session and checked again in the commit transaction under `SELECT ... FOR SHARE` on the namespace row, which a rotation's `UPDATE` waits for, so an upload that started before a rotation cannot commit after it. Content therefore never lands under an epoch older than the one current when it was committed.
- New `ErrorReason.STALE_KEY_EPOCH`.

### Removal and departure: rotation is required, enforced by the server

- Removing a member is owner only (unchanged); a member can leave (`LeaveShare`); deleting an account drops its memberships. All three set `namespaces.rotation_required` (migration `00022_rotation_required.sql`) in the same transaction that drops the membership (`RemoveMember`, `LeaveShare`, and `DeleteAccount` for every vault the user belonged to; vaults the user owned are deleted outright).
- While the flag is set, `StartUpload` and `CommitUpload` on the vault are refused with `FAILED_PRECONDITION` / `ROTATION_REQUIRED`. The commit reads the flag under the same `SELECT ... FOR SHARE` as the epoch, and the flag is set with an `UPDATE` (exclusive), so a session begun before the departure either commits before it or is refused. `RotateNamespaceKey` clears the flag in the same statement as the epoch bump. `GetNamespaceKey` and `ListVaultMembers` expose `rotation_required`, so clients can rotate proactively.
- Clients rotate by themselves: an owner's or editor's engine that gets `ROTATION_REQUIRED` generates a key, seals it to the members from `ListVaultMembers`, calls `RotateNamespaceKey`, and redoes the upload. If someone else rotated first (`STALE_KEY_EPOCH`, or the flag already cleared) it just refetches the keys. The desktop also checks the flag when it starts a vault mount; the web app checks it when it loads the keys for an upload. Viewers cannot upload, so they never need to. A locked desktop cannot rotate: the upload fails with the locked-vault error, stays queued and is reported in `status`, and goes through after unlocking.
- The web share dialog and `syncvault vault remove <name> <email>` still rotate straight after removing, so the window is normally empty; the flag covers the cases where they do not run.

### Invite versus rotation

`ShareFolder` on a vault checks, inside its transaction and after taking `FOR SHARE` on the namespace row, that every invitee holds a sealed key at the current epoch. `RotateNamespaceKey` takes the row exclusively (the compare-and-set `UPDATE`) and then reads the members. So the two serialise: if the invite commits first, the rotation sees the new member without a key in its set and fails `FAILED_PRECONDITION`, and the rotating client lists members again and retries; if the rotation commits first, the invite fails with `STALE_KEY_EPOCH` (the invitee has keys, but only for older epochs) and the inviting client seals the new key (`GrantAccess` seals every epoch) and invites again. The CLI and the web dialog both do that retry. `PutNamespaceKeys` also runs under the epoch lock. Lock order is always tree locks, then the epoch row, so these cannot deadlock.

### Clients

- Desktop (`syncengine.Vault`) holds a keyset (current epoch and all keys) and a `Refresh` callback that fetches the keys again. New chunks and file hashes use one epoch snapshot per upload; `StartUpload` carries it. On `STALE_KEY_EPOCH` at start or commit, or when no key opens a downloaded chunk, the engine refreshes and redoes the work under the new key. `vault.Manager` gains `VaultKeys`, `Rotate` and `RemoveMember`; `GrantAccess` seals every epoch.
- Web (`src/crypto/keys.ts`) caches a keyring per vault, decrypts by trying epochs, uploads under the current one and, on `STALE_KEY_EPOCH`, fetches the keys and redoes the upload once.
- The simulator rotates vault keys in even seeds and has members leave. The in-memory server accepts any epoch's key for chunk validity, refuses old-epoch uploads and sessions and uploads while a rotation is owed, and reports any chunk committed after a departure that opens under a key the leaver held; the run also checks every device against the server and that no stored chunk holds plaintext.

## Consequences

- Forward secrecy for new content after a rotation; no forward secrecy for old content, by design.
- A rotation costs one RPC plus one sealed box per member; no bulk re-encryption.
- Members' sealed key rows grow by one per rotation per member; fine for the expected sizes.
- A member with a stale cached key hits one refused request and recovers by itself.
- A rotation racing with `ShareFolder` can leave a just-added member without the newest key until the next rotation or until the owner re-seals it (they see "vault locked/not found" until then); the owner's client normally holds the epoch and fixes it by sharing again.
