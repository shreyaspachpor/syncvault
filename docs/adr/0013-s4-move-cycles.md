# ADR 0013: S4 move cycles

Status: accepted (S4)

## Context

The spec asks for a move CRDT: offline folder moves on several devices must merge without cycles or lost files, as in Kleppmann et al.'s replicated tree. Their algorithm gives every move a global timestamp, and a replica undoes later moves, applies a newly arrived earlier one, and redoes them, skipping any move that would make a cycle.

SyncVault already has a central, serial order: `Move` runs under the namespace tree lock, so the server's commit order is the timestamp order, and the server never needs to undo or redo. The server's check ("is the new parent inside the moved folder?") is exactly Kleppmann's per-move cycle test, evaluated against the tree as it is when the move arrives. What was missing was the client side: a rejected move (`INVALID_ARGUMENT`) was treated like any "blocked" move, so the engine deleted the old folder and re-created the folder at its new path, and the simulator showed duplicated folders and lost folder identity (and history) in every cycle case.

## Decisions

- **Server order is the CRDT order; no undo-do-redo.** The first `Move` to commit wins; a later one that would put a folder inside itself (directly, or through folders other devices moved meanwhile) is dropped. This gives the guarantees of the algorithm (convergence, no cycle, no orphan) with no extra state. Concurrent moves of the same folder to different parents stay last-commit-wins, as before.
- **New error reason `MOVE_CYCLE`** (`FAILED_PRECONDITION`, enum value 10, after the key-rotation reasons) replaces `INVALID_ARGUMENT` for this case. The tree-lock transaction is unchanged. Moving a folder into itself is the same case.
- **The losing device undoes its move locally.** On `MOVE_CYCLE` the engine renames the folder from its new path back to its last synced path (edits inside travel with it), queues it for a re-check and pulls. The change log then moves it to wherever the server has it. The folder is never deleted or re-created, so no file or history is lost, and the local tree never holds a cycle (an OS rename into itself fails anyway).
- **A possible local folder move goes before a pull.** When a pull is due and a queued path is a folder not yet synced (a possible move; a missing folder is not enough, it may be a delete that the pull must see first), the engine handles local work first (at most 200 steps in a row). Plain file work never delays a pull, because shared-folder setup relies on pulling first. Otherwise a device that came back online applied the other device's winning move on top of its own unsynced one, placing folders inside a folder that had moved on disk, and the move it lost was re-created as a new folder. A local step that fails with `NOT_FOUND` (a folder deleted elsewhere) forces a pull first.
- **Remote placement is re-checked top-down.** When a pull moves a folder under a folder that is still inside it here, or places a new folder where the state still holds another item, the engine first brings those folders to where the server has them, then places the item.
- **A `Move` that fails on the network is retried before the old path's delete.** The engine remembers the intended new path; if the held-back delete of the old path comes due first, it re-queues the new path instead of deleting. Before, a dropped request turned a folder move into delete plus re-create.

## Consequences

- Contract change: one new `ErrorReason`. Old clients treat `FAILED_PRECONDITION` as an ordinary failure and retry it; they do not corrupt anything.
- Which of two conflicting moves wins depends on who reaches the server first, not on when the user moved; Kleppmann's timestamps would pick by clock. A user's winning move can also be undone on another device's disk only through the normal pull, never by data loss.
- A move whose new parent was deleted elsewhere still follows the existing rule: the item is created again around the deleted parent (edit wins over delete); it is not a cycle case.
