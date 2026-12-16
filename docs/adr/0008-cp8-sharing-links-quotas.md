# ADR 0008: CP8 sharing, public links and quotas

- Status: Accepted (made autonomously while the user was away; listed for their review)
- Date: 2026-12-07

## Context

CP8 adds `ShareService`, `LinkService`, `AccountService`, the public pages at `/s/{token}` and quota enforcement. The spec fixes the namespace model ("every shared folder is its own namespace mounted into each member's tree") and the `public_links` table. It does not say how a mount is represented, how chunks move with a shared subtree, or how items cross namespaces in `Move`. The choices below fill those gaps.

## Decision

- **A mount is a files row.** New column `files.mount_namespace_id`. A row with it set is a folder that stands for a whole shared namespace, so it lists, sorts, renames and syncs like any folder, and the existing unique-name index handles mount name clashes.
  - **Owner's mount.** The shared folder's own row stays where it was and becomes the owner's mount. Its id and path don't change; its children move.
  - **Members' mounts.** Each member gets a new row at the top of their root, named after the folder. A clash becomes `Photos (from Asha)`, then `Photos (from Asha) 2`.
  - `namespace_members.mount_parent_id` and `mount_name` record where the mount was created; the files row is the source of truth. That FK is now `ON DELETE SET NULL`, so purging the parent folder can't fail on it.
  - `ListFolder(folder_id = mount)` lists the top of the shared namespace, and `ListSharedWithMe` maps every mount id to its namespace. It includes the caller's own shares with role `owner`.
- **Sharing moves chunks by copy.**
  - Before the transaction, every chunk referenced by any version in the subtree (trash included) is copied server-side (`CopyObject`, 16 in parallel) to `{new_ns}/…`. That keeps the rule that every storage key starts with its namespace id, so CP9's GC never sees one object shared by two namespaces.
  - The transaction then takes the tree locks, re-reads the chunk list and copies any chunk committed in between. It creates the namespace, inserts the chunk rows with the moved reference counts, releases those counts in the root, and moves the subtree, whose top level becomes the new namespace's top. It also adds the members.
  - **Change log.** The root gets `delete` for the moved live items and `move` for the folder; the new namespace gets `create` for them; each member's root gets `create` for their mount.
  - **Quota.** The owner is charged for the new namespace's chunks without a quota check, since sharing must not fail on quota. The released copies in the root keep counting until chunk GC removes them (CP9), as after any delete.
  - Nested shares are refused: a folder inside a shared namespace, or one containing a mount.
  - Re-sharing through the owner's mount adds members; inviting an existing member changes their role. Invites must name existing accounts.
- **Streams follow memberships.** Membership changes (`ShareFolder`, `RemoveMember`, `LeaveShare`, `DeleteAccount`) publish `user:{id}:memberships` after the commit, a third pattern on each instance's hub subscription. That user's `WatchChanges` streams re-read their namespaces: an all-namespaces stream starts watching new ones and sends each one's current seq, and every stream drops the namespaces the user lost. `UpdateMemberRole` publishes nothing, because roles are checked on every RPC.
- **Upload sessions follow their namespace.** A commit whose file or parent folder moved to another namespace since `StartUpload` fails with `FailedPrecondition` ("start the upload again") instead of writing into the wrong namespace.
- **Cross-namespace Move (spec "Renames and moves").**
  - `MoveRequest` gains `new_namespace_id`: with an empty `new_parent_id`, it names the namespace whose top level to move to. Before this there was no way to say "the top of my root" from inside a share. A mount as `new_parent_id` means the top of its shared namespace.
  - The caller needs write access at both ends. The live subtree is recreated in the target with new ids and each file's current version as version 1, with no bytes copied beyond chunks the target lacks (`CopyObject`, as above). The source goes to its namespace's trash with its history, and the target's owner is charged with the quota check.
  - Moving a mount into a share is refused.
- **Quota.** `StartUpload` checks the stored size of the missing chunks against the namespace owner's quota. `CommitUpload` charges `used_bytes` with `UPDATE … RETURNING used_bytes > quota_bytes`, and an overrun rolls back the whole commit, so no version is written. `QUOTA_BYTES_DEFAULT` (default 5 GiB) sets new accounts' `quota_bytes`.
- **Public links.**
  - **Creating.** Owners and editors may create links (on a mount, the role in the shared namespace counts); viewers may not.
  - **Token.** 32 random bytes in base64url, of which only the SHA-256 is stored. `CreateLink` ignores its `idempotency_key`, because a stored replay would put the token in the database in plain text.
  - **Pages.** `/s/{token}` is server-rendered HTML with no JavaScript, served with `no-referrer`, `no-store`, a strict CSP and `X-Frame-Options: DENY`. Folder links navigate with `?f=<id>` checked against the linked subtree, and do not descend into mounts inside it. `?dl=1` streams the current version, verifying every chunk's BLAKE3 hash; a bad chunk aborts the connection.
  - **Limits.** Downloads are counted atomically before the first byte and limited to 30 per minute per IP. Unknown, revoked, expired, used-up, deleted and out-of-scope requests are all a bare 404.
  - **Unlocking.** `POST /s/{token}/unlock` checks the argon2id password, limited to 10 attempts per minute per IP. It sets `sv_link`, an HttpOnly, SameSite=Lax, one-hour cookie scoped to that link's path, holding an HMAC derived from `JWT_SECRET`. A file link then goes straight to its download.
- **Account deletion** requires the password, or a fresh passkey assertion from `BeginPasskeyLogin` whose user handle must be the caller's (`auth.Reauthenticate`, rate-limited per user like logins).
  - One transaction writes `delete` changes for other members' mounts of the user's shares, then deletes the user's namespaces (cascading files, chunk rows, change log, members and those mounts) and the user (devices, sessions, passkeys, links).
  - The user's streams are closed through the revocation channel. Chunk objects are left for CP9's orphan cleanup.

## Consequences

- One storage-level copy per chunk when a folder is first shared or moved across namespaces: O(chunks) `CopyObject` calls, outside the tree lock.
- A moved item gets a new id and loses its version history in the target; the history stays in the source's trash for 30 days.
- `FileInfo.mount_namespace_id` marks a mount, so clients can tell mounts apart in any listing; `ListSharedWithMe` adds the role and owner. The desktop client runs one sync engine per mount, and view-only mounts are read-only on disk.
