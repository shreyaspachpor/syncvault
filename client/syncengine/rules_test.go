package syncengine

import (
	"slices"
	"strings"
	"testing"

	"github.com/shreyaspachpor/syncvault/pkg/names"
)

// One test per row of the spec's conflict rules table (rows 1 and 6 are also covered by
// TestStaleCommitTakesServerConflictedCopy and TestOfflineEditsMakeConflictedCopyAndConverge).

// Row 1: an edit committed on an old base_version is saved as a conflicted copy; both sides keep their work.
func TestRuleStaleEditMakesConflictedCopy(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("plan.txt", "v1")
	settle(t, s, a, b)
	a.e.Pause()
	b.write("plan.txt", "B's edit")
	settle(t, s, b)
	a.write("plan.txt", "A's edit")
	a.e.Resume()
	settle(t, s, a, b)
	tr := converged(t, a, b)
	if !slices.Contains(tr, "plan.txt=B's edit") || !slices.ContainsFunc(tr, func(x string) bool {
		return strings.HasPrefix(x, "plan (conflicted copy from A ") && strings.HasSuffix(x, ").txt=A's edit")
	}) {
		t.Fatalf("tree %v", tr)
	}
}

// Row 2: an edit to a file deleted elsewhere wins; the file (and its folder) come back with the new version.
func TestRuleEditWinsOverDelete(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("docs/a.txt", "v1")
	settle(t, s, a, b)
	b.e.Pause()
	b.write("docs/a.txt", "edited offline")
	a.remove("docs/a.txt")
	a.remove("docs")
	settle(t, s, a)
	b.e.Resume()
	settle(t, s, a, b)
	if tr := converged(t, a, b); !slices.Equal(tr, []string{"docs/", "docs/a.txt=edited offline"}) {
		t.Fatalf("tree %v", tr)
	}
}

// Row 3: two moves or renames of the same file: the last commit wins on the path; content is never lost.
func TestRuleTwoMovesLastWins(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("f.txt", "content")
	settle(t, s, a, b)
	a.e.Pause()
	b.e.Pause()
	a.rename("f.txt", "from-a.txt", false)
	b.rename("f.txt", "from-b.txt", false)
	a.e.Resume()
	settle(t, s, a)
	b.e.Resume()
	settle(t, s, a, b)
	if tr := converged(t, a, b); !slices.Equal(tr, []string{"from-b.txt=content"}) {
		t.Fatalf("tree %v", tr)
	}
	if n := b.api.count("StartUpload"); n != 0 {
		t.Fatalf("B uploaded %d times for a rename", n)
	}
}

// Row 4: a new file whose name is already taken is saved as a conflicted copy.
func TestRuleNewFileNameTaken(t *testing.T) {
	s, a, b := newWorld(t)
	settle(t, s, a, b)
	a.e.Pause()
	b.e.Pause()
	a.write("Same.txt", "from A")
	b.write("same.txt", "from B") // case-insensitive clash
	b.e.Resume()
	settle(t, s, b)
	a.e.Resume()
	settle(t, s, a, b)
	tr := converged(t, a, b)
	if len(tr) != 2 || !slices.Contains(tr, "same.txt=from B") || !strings.HasSuffix(tr[0], ").txt=from A") {
		t.Fatalf("tree %v", tr)
	}
}

// The server picks the conflicted-copy name, and an older copy that never synced may already have it on this disk.
func TestConflictedCopyNeverOverwritesAnUnsyncedOne(t *testing.T) {
	s, a, b := newWorld(t)
	settle(t, s, a, b)
	b.write("notes.md", "from B")
	settle(t, s, b) // A has not seen it yet
	a.write("notes.md", "newer")
	f, err := a.fs.Create("/sync/" + names.Conflict("notes.md", "A", s.clock.Now(), 1)) // no event: not queued yet
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("older"))
	_ = f.Close()
	a.e.mu.Lock()
	a.e.remoteDirty = false // A uploads before it pulls
	a.e.mu.Unlock()
	if _, err := a.e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	settle(t, s, a, b)
	var got []string
	for _, x := range converged(t, a, b) {
		_, content, _ := strings.Cut(x, "=")
		got = append(got, content)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"from B", "newer", "older"}) {
		t.Fatalf("contents %v", got)
	}
}

// Row 5: a folder deleted while it holds unsynced edits: the edited files survive, the folder is recreated.
func TestRuleDeletedFolderKeepsUnsyncedEdits(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("proj/keep.txt", "v1")
	a.write("proj/other.txt", "other")
	settle(t, s, a, b)
	b.e.Pause()
	b.write("proj/keep.txt", "unsynced edit")
	b.write("proj/new.txt", "unsynced new file")
	a.remove("proj/keep.txt")
	a.remove("proj/other.txt")
	a.remove("proj")
	settle(t, s, a)
	b.e.Resume()
	settle(t, s, a, b)
	want := []string{"proj/", "proj/keep.txt=unsynced edit", "proj/new.txt=unsynced new file"}
	if tr := converged(t, a, b); !slices.Equal(tr, want) {
		t.Fatalf("tree %v, want %v", tr, want)
	}
}

// Row 6: a local change while a newer server version arrives: the local file becomes a conflicted copy and
// is uploaded, then the server version is written.
func TestRuleLocalChangeVsNewerServerVersion(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("n.txt", "v1")
	settle(t, s, a, b)
	a.write("n.txt", "v2 from A")
	settle(t, s, a)
	b.write("n.txt", "local edit on B") // not yet uploaded when v2 arrives
	b.e.mu.Lock()
	b.e.queue, b.e.queued = nil, map[string]bool{} // the watcher has not reported it yet
	b.e.mu.Unlock()
	settle(t, s, a, b)
	tr := converged(t, a, b)
	if len(tr) != 2 || !slices.Contains(tr, "n.txt=v2 from A") || !strings.HasSuffix(tr[0], ").txt=local edit on B") {
		t.Fatalf("tree %v", tr)
	}
}

// Rename and move detection: a delete plus a create with the same content becomes one Move, in either
// event order, for files and for folders; the other device renames instead of downloading.
func TestRenameAndMoveSendMove(t *testing.T) {
	for _, createFirst := range []bool{false, true} {
		s, a, b := newWorld(t)
		a.write("dir/big.bin", strings.Repeat("x", 300<<10))
		a.write("dir/small.txt", "small")
		settle(t, s, a, b)
		puts, plans := s.Puts, b.api.count("GetDownloadPlan")

		a.rename("dir/small.txt", "small-renamed.txt", createFirst)
		settle(t, s, a, b)
		a.rename("dir", "moved/dir2", createFirst)
		settle(t, s, a, b)

		want := []string{"moved/", "moved/dir2/", "moved/dir2/big.bin=" + strings.Repeat("x", 300<<10), "small-renamed.txt=small"}
		if tr := converged(t, a, b); !slices.Equal(tr, want) {
			t.Fatalf("createFirst=%v: tree %v", createFirst, tr)
		}
		if a.api.count("StartUpload") != 2 || s.Puts != puts {
			t.Fatalf("createFirst=%v: re-uploaded (%d starts, %d puts)", createFirst, a.api.count("StartUpload"), s.Puts-puts)
		}
		if n := a.api.count("Move"); n != 2 {
			t.Fatalf("createFirst=%v: %d moves, want 2", createFirst, n)
		}
		if n := b.api.count("GetDownloadPlan") - plans; n != 0 {
			t.Fatalf("createFirst=%v: B downloaded %d files for moves", createFirst, n)
		}
	}
}

// S4: A moved into B on one device while B moved into A on the other. The server's order decides: the first
// Move wins, the second is dropped with MOVE_CYCLE, and its device puts the folder back, with the edits made
// inside it, instead of deleting and re-creating the folder.
func TestMoveCycleLoserUndoesItsMove(t *testing.T) {
	for _, loser := range []string{"A", "B"} {
		s, a, b := newWorld(t)
		a.write("X/x.txt", "x")
		a.write("Y/y.txt", "y")
		settle(t, s, a, b)
		folders := s.FolderIDs()
		a.e.Pause()
		b.e.Pause()
		a.rename("X", "Y/X", false)
		b.rename("Y", "X/Y", false)
		b.write("X/Y/edit.txt", "made in the folder that lost") // never sent before the move is dropped
		first, second := a, b
		if loser == "A" {
			first, second = b, a
		}
		first.e.Resume()
		settle(t, s, first)
		second.e.Resume()
		settle(t, s, a, b)

		if s.Cycles != 1 {
			t.Fatalf("loser %s: %d moves dropped, want 1", loser, s.Cycles)
		}
		if err := s.CheckTree(); err != nil {
			t.Fatal(err)
		}
		tr := converged(t, a, b)
		var files int
		var edit bool
		for _, x := range tr {
			if strings.Contains(x, "=") {
				files++
			}
			edit = edit || strings.HasSuffix(x, "/edit.txt=made in the folder that lost")
		}
		if files != 3 || !edit {
			t.Fatalf("loser %s: lost a file: %v", loser, tr)
		}
		after := s.FolderIDs()
		if len(after) != len(folders) {
			t.Fatalf("loser %s: %d folders became %d (re-created instead of undone)", loser, len(folders), len(after))
		}
		for id := range folders {
			if !after[id] {
				t.Fatalf("loser %s: folder %s was deleted", loser, id)
			}
		}
		if n := second.api.count("Delete"); n != 0 {
			t.Fatalf("loser %s: %d deletes", loser, n)
		}
	}
}

// A folder that was moved on the server to somewhere it can no longer go is put back by its device even when
// a file inside was edited meanwhile: the edit syncs from the restored location.
func TestMoveCycleKeepsEditsInsideUndoneFolder(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("X/x.txt", "x")
	a.write("Y/y.txt", "y")
	settle(t, s, a, b)
	a.e.Pause()
	b.e.Pause()
	a.rename("X", "Y/X", false)
	b.rename("Y", "X/Y", false)
	b.write("X/Y/y.txt", "edited by B")
	a.e.Resume()
	settle(t, s, a)
	b.e.Resume()
	settle(t, s, a, b)
	tr := converged(t, a, b)
	var edited bool
	for _, x := range tr {
		edited = edited || strings.HasSuffix(x, "y.txt=edited by B")
	}
	if !edited {
		t.Fatalf("B's edit is gone: %v", tr)
	}
	if err := s.CheckTree(); err != nil {
		t.Fatal(err)
	}
}

// A share's folder that goes missing and comes back within MoveWindow is not held any more, or the engine would
// re-check it in a tight loop.
func TestMountFolderBackWithinTheHoldSettles(t *testing.T) {
	w, a, _ := newWorld(t)
	_ = a.fs.MkdirAll("/sync/Team")
	a.e.NotifyLocal("Team")
	settle(t, w, a)
	ent, ok, err := a.db.Get("Team")
	if err != nil || !ok {
		t.Fatalf("Team not synced: %v", err)
	}
	if err := a.e.markMount("Team", ent.FileID, "ns-team"); err != nil {
		t.Fatal(err)
	}
	a.remove("Team")
	if _, err := a.e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !a.e.holding("Team") {
		t.Fatal("the missing share folder is not held as a possible move")
	}
	_ = a.fs.MkdirAll("/sync/Team")
	a.e.NotifyLocal("Team")
	settle(t, w, a)
}
