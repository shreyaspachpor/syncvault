package syncengine

import (
	"bytes"
	"crypto/rand"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shreyaspachpor/syncvault/client/syncengine/memserver"
)

func newWorld(t *testing.T) (*world, *device, *device) {
	c := &fakeClock{t: time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)}
	s := &world{Server: memserver.New(c.Now), clock: c}
	return s, newDevice(t, s, "A"), newDevice(t, s, "B")
}

func TestTwoDevicesSyncCreateEditDelete(t *testing.T) {
	s, a, b := newWorld(t)
	settle(t, s, a, b)

	a.write("docs/notes.txt", "hello")
	settle(t, s, a, b)
	if got, ok := b.read("docs/notes.txt"); !ok || got != "hello" {
		t.Fatalf("B has %q, %v", got, ok)
	}

	b.write("docs/notes.txt", "hello from B")
	settle(t, s, a, b)
	if got, _ := a.read("docs/notes.txt"); got != "hello from B" {
		t.Fatalf("A has %q", got)
	}

	_ = a.fs.Remove("/sync/docs/notes.txt")
	a.e.NotifyLocal("docs/notes.txt")
	_ = a.fs.Remove("/sync/docs")
	a.e.NotifyLocal("docs")
	settle(t, s, a, b)
	if tr := b.tree(); len(tr) != 0 {
		t.Fatalf("B still has %v", tr)
	}
	if st := a.e.Status(); len(st.Recent) == 0 || st.Recent[0].Action != "delete" {
		t.Fatalf("recent = %+v", st.Recent)
	}
}

func TestEchoSuppression(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("x.bin", "payload")
	settle(t, s, a, b)
	if a.api.count("StartUpload") != 1 {
		t.Fatalf("A uploads = %d", a.api.count("StartUpload"))
	}
	// The watcher reports B's own download; it must not be uploaded back.
	b.e.NotifyLocal("x.bin")
	settle(t, s, a, b)
	if n := b.api.count("StartUpload"); n != 0 {
		t.Fatalf("B uploaded its own download %d times", n)
	}
	if _, ok := b.e.selfWrites["x.bin"]; ok {
		t.Fatal("the self-write tag was not consumed")
	}
}

func TestIgnoredFilesStayLocal(t *testing.T) {
	s, a, b := newWorld(t)
	a.write(".syncvaultignore", "*.log\n")
	a.write("debug.log", "noise")
	a.write("Thumbs.db", "x")
	a.write("keep.txt", "k")
	settle(t, s, a, b)
	if got := b.tree(); !slices.Equal(got, []string{".syncvaultignore=*.log\n", "keep.txt=k"}) {
		t.Fatalf("B has %v", got)
	}
}

func TestOfflineEditsMakeConflictedCopyAndConverge(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("report.txt", "v1")
	settle(t, s, a, b)

	a.e.Pause()
	b.e.Pause()
	a.write("report.txt", "edit from A")
	b.write("report.txt", "edit from B")
	b.e.Resume()
	settle(t, s, a, b) // B's edit reaches the server first
	a.e.Resume()
	settle(t, s, a, b)

	ta, tb := a.tree(), b.tree()
	if !slices.Equal(ta, tb) {
		t.Fatalf("not converged:\nA %v\nB %v", ta, tb)
	}
	if len(ta) != 2 || ta[1] != "report.txt=edit from B" ||
		!strings.HasPrefix(ta[0], "report (conflicted copy from A ") || !strings.HasSuffix(ta[0], ").txt=edit from A") {
		t.Fatalf("unexpected tree %v", ta)
	}
	if c := a.e.Conflicts(); len(c) != 1 {
		t.Fatalf("A conflicts = %v", c)
	}
	var sawEvent bool
	for len(a.e.Events()) > 0 {
		if ev := <-a.e.Events(); ev.Kind == ConflictCreated {
			sawEvent = true
		}
	}
	if !sawEvent {
		t.Fatal("no ConflictCreated event")
	}
}

func TestStaleCommitTakesServerConflictedCopy(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("f.txt", "v1")
	settle(t, s, a, b)
	b.write("f.txt", "from B")
	settle(t, s, b) // A has not seen B's version yet
	a.write("f.txt", "from A")
	// A uploads before pulling remote changes: its commit is stale, so the server keeps A's bytes as a copy.
	a.e.mu.Lock()
	a.e.remoteDirty = false
	a.e.mu.Unlock()
	if _, err := a.e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	settle(t, s, a, b)
	ta, tb := a.tree(), b.tree()
	if !slices.Equal(ta, tb) || len(ta) != 2 || ta[1] != "f.txt=from B" || !strings.HasSuffix(ta[0], ").txt=from A") {
		t.Fatalf("A %v\nB %v", ta, tb)
	}
}

func TestDeltaEditUploadsOnlyChangedChunks(t *testing.T) {
	s, a, b := newWorld(t)
	data := make([]byte, 12<<20)
	_, _ = rand.Read(data)
	a.write("big.bin", string(data))
	settle(t, s, a, b)
	before := s.Puts
	data[6<<20] ^= 0xff
	a.write("big.bin", string(data))
	settle(t, s, a, b)
	if n := s.Puts - before; n < 1 || n > 2 {
		t.Fatalf("edit uploaded %d chunks, want 1-2", n)
	}
	if got, _ := b.read("big.bin"); !bytes.Equal([]byte(got), data) {
		t.Fatal("B's copy differs")
	}
}

func TestRestartResumesFromCursorAndMerkle(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("one.txt", "1")
	settle(t, s, a, b)
	cursor, _ := b.db.Cursor("")
	if cursor == 0 {
		t.Fatal("B stored no cursor")
	}
	a.write("two.txt", "2")
	settle(t, s, a)
	// "Restart" B: a new engine on the same disk and state.
	b2 := *b
	e, err := New(b.e.cfg, Deps{FS: b.fs, Clock: s.clock, API: b.api, Store: b.db, Logger: b.e.log})
	if err != nil {
		t.Fatal(err)
	}
	b2.e = e
	settle(t, s, a, &b2)
	if got := b2.tree(); !slices.Equal(got, []string{"one.txt=1", "two.txt=2"}) {
		t.Fatalf("B after restart: %v", got)
	}
	if n := b.api.count("GetDownloadPlan"); n != 2 {
		t.Fatalf("B fetched %d plans, want 2 (no re-download of one.txt)", n)
	}
}

// Step is deterministic: the same inputs give the same calls and the same disk.
func TestStepIsDeterministic(t *testing.T) {
	run := func() ([]string, []string, []string) {
		s, a, b := newWorld(t)
		for i := range 5 {
			a.write(path.Join("d", string(rune('a'+i))+".txt"), strings.Repeat("x", i*1000))
			b.write(path.Join("e", string(rune('a'+i))+".txt"), strings.Repeat("y", i*1000))
		}
		a.write("shared.txt", "A")
		b.write("shared.txt", "B")
		settle(t, s, a, b)
		return append(slices.Clone(a.api.calls), b.api.calls...), a.tree(), b.tree()
	}
	c1, a1, b1 := run()
	c2, a2, b2 := run()
	if !slices.Equal(c1, c2) || !slices.Equal(a1, a2) || !slices.Equal(b1, b2) {
		t.Fatalf("runs differ:\n%v\n%v", c1, c2)
	}
	if !slices.Equal(a1, b1) {
		t.Fatalf("not converged:\nA %v\nB %v", a1, b1)
	}
}

func TestStatusStates(t *testing.T) {
	s, a, _ := newWorld(t)
	if st := a.e.Status().State; st != "offline" { // no change stream yet
		t.Fatalf("state %q", st)
	}
	a.e.setStream(true)
	if st := a.e.Status().State; st != "syncing" {
		t.Fatalf("state %q", st)
	}
	settle(t, s, a)
	if st := a.e.Status(); st.State != "synced" || st.Queue != 0 {
		t.Fatalf("status %+v", st)
	}
	a.e.Pause()
	if st := a.e.Status().State; st != "paused" {
		t.Fatalf("state %q", st)
	}
}

// heldFS refuses to rename onto a path while it is "held open", as Windows does.
type heldFS struct {
	*MemFS
	held  string
	fails int
}

func (h *heldFS) Rename(a, b string) error {
	if strings.HasSuffix(strings.ReplaceAll(b, "\\", "/"), h.held) && h.fails > 0 {
		h.fails--
		return errors.New("the file is in use by another process")
	}
	return h.MemFS.Rename(a, b)
}

func TestDownloadOntoHeldFileIsRetriedNotSkipped(t *testing.T) {
	s, a, b := newWorld(t)
	a.write("doc.txt", "v1")
	settle(t, s, a, b)
	h := &heldFS{MemFS: b.fs, held: "/sync/doc.txt", fails: 6} // outlasts one step's in-place retries
	b.e.fs = h
	a.write("doc.txt", "v2")
	settle(t, s, a)
	var errs int
	for range 50 {
		b.e.NotifyRemote(s.Seq())
		if _, err := b.e.Step(t.Context()); err != nil {
			errs++
		}
		s.clock.Advance(time.Minute) // past the step backoff
	}
	if got, _ := b.read("doc.txt"); got != "v2" {
		t.Fatalf("B has %q after the file was released", got)
	}
	if errs == 0 {
		t.Fatal("the held file never failed a step")
	}
}
