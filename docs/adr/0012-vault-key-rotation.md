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

### Removal

- Removing a member is owner only (unchanged). In the clients it is one flow: remove, then rotate to the remaining members. The web share dialog and `syncvault vault remove <name> <email>` do both; each also offers a plain **Rotate key** (`syncvault vault rotate <name>`) for owners and editors.
- The server does **not** force a rotation after a removal or after a member leaves. If the remover's client dies between the two steps, or a member leaves on their own, the vault stays on the old key until someone with write access rotates. A forced rule ("uploads blocked until rotated") would need a new vault state and a client able to rotate in the background; not done, see known gaps.

### Clients

- Desktop (`syncengine.Vault`) holds a keyset (current epoch and all keys) and a `Refresh` callback that fetches the keys again. New chunks and file hashes use one epoch snapshot per upload; `StartUpload` carries it. On `STALE_KEY_EPOCH` at start or commit, or when no key opens a downloaded chunk, the engine refreshes and redoes the work under the new key. `vault.Manager` gains `VaultKeys`, `Rotate` and `RemoveMember`; `GrantAccess` seals every epoch.
- Web (`src/crypto/keys.ts`) caches a keyring per vault, decrypts by trying epochs, uploads under the current one and, on `STALE_KEY_EPOCH`, fetches the keys and redoes the upload once.
- The simulator rotates vault keys in even seeds. The in-memory server accepts any epoch's key for chunk validity, refuses old-epoch uploads and sessions, and the run still checks every device against the server and that no stored chunk holds plaintext.

## Consequences

- Forward secrecy for new content after a rotation; no forward secrecy for old content, by design.
- A rotation costs one RPC plus one sealed box per member; no bulk re-encryption.
- Members' sealed key rows grow by one per rotation per member; fine for the expected sizes.
- A member with a stale cached key hits one refused request and recovers by itself.
- A rotation racing with `ShareFolder` can leave a just-added member without the newest key until the next rotation or until the owner re-seals it (they see "vault locked/not found" until then); the owner's client normally holds the epoch and fixes it by sharing again.
