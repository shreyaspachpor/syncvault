package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/pkg/merkle"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/retention"
)

// session registers a fresh account; it returns the session, the email and the root namespace id.
func session(t *testing.T) (*v1.Session, string, string) {
	t.Helper()
	email := newEmail()
	s := register(t, email, "linux").Msg.GetSession()
	var ns string
	if err := pool.QueryRow(t.Context(), `SELECT root_namespace_id::text FROM users WHERE id = $1`, s.GetUserId()).Scan(&ns); err != nil {
		t.Fatal(err)
	}
	return s, email, ns
}

type logRow struct {
	action, file string
	version      int64
	actor        string
}

func changeLog(t *testing.T, ns string) []logRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT action, file_id::text, version_no, COALESCE(actor_device_id::text, '')
		FROM change_log WHERE namespace_id = $1 ORDER BY seq`, ns)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []logRow
	for rows.Next() {
		var r logRow
		if err := rows.Scan(&r.action, &r.file, &r.version, &r.actor); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func listChanges(t *testing.T, c syncvaultv1connect.SyncServiceClient, tok, ns string, since int64, limit int32) (*v1.ListChangesResponse, error) {
	t.Helper()
	res, err := c.ListChanges(t.Context(), bearer(&v1.ListChangesRequest{NamespaceId: ns, SinceSeq: since, Limit: limit}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func uuid(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestChangeLogPerMutation(t *testing.T) {
	s, _, ns := session(t)
	tok, dev := s.GetAccessToken(), s.GetDeviceId()
	a, err := mkdir(t, tok, "", "A")
	if err != nil {
		t.Fatal(err)
	}
	b, err := mkdir(t, tok, a.GetId(), "B")
	if err != nil {
		t.Fatal(err)
	}
	up, _ := doUpload(t, tok, upload{parent: a.GetId(), name: "f.txt"}, []byte("one"))
	f := up.GetFile().GetId()
	doUpload(t, tok, upload{fileID: f, base: 1}, []byte("two"))
	cc, _ := doUpload(t, tok, upload{fileID: f, base: 1}, []byte("three")) // stale base: a conflicted copy
	if !cc.GetConflictedCopy() || cc.GetFile().GetParentId() != a.GetId() {
		t.Fatalf("want a conflicted copy in A: %v", cc)
	}
	c := cc.GetFile().GetId()
	if _, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: f, NewParentId: b.GetId()}, tok)); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreVersion(t, tok, f, 1); err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, a.GetId(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := untrash(t, tok, a.GetId()); err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, c, false); err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, c, true); err != nil {
		t.Fatal(err)
	}

	got := changeLog(t, ns)
	head := []logRow{
		{"create", a.GetId(), 0, dev}, {"create", b.GetId(), 0, dev}, {"create", f, 1, dev}, {"update", f, 2, dev},
		{"create", c, 1, dev}, {"move", f, 0, dev}, {"update", f, 3, dev},
	}
	subtree := []string{a.GetId(), b.GetId(), f, c}
	if len(got) != len(head)+2*len(subtree)+2 {
		t.Fatalf("%d rows: %v", len(got), got)
	}
	if !slices.Equal(got[:len(head)], head) {
		t.Fatalf("rows %v, want %v", got[:len(head)], head)
	}
	for i, action := range []string{"delete", "restore"} {
		part := got[len(head)+i*len(subtree):][:len(subtree)]
		var ids []string
		for _, r := range part {
			if r.action != action || r.version != 0 || r.actor != dev {
				t.Fatalf("%s rows: %v", action, part)
			}
			ids = append(ids, r.file)
		}
		slices.Sort(ids)
		want := slices.Clone(subtree)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("%s rows cover %v, want %v", action, ids, want)
		}
	}
	tail := got[len(got)-2:]
	if tail[0] != (logRow{"delete", c, 0, dev}) || tail[1] != (logRow{"delete", c, 0, dev}) {
		t.Fatalf("trash then purge: %v", tail)
	}

	// ListChanges carries each file's current state; the purged copy has none.
	res, err := listChanges(t, syncc, tok, ns, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.GetChanges()) != len(got) || res.GetHasMore() {
		t.Fatalf("%d changes, has_more %v", len(res.GetChanges()), res.GetHasMore())
	}
	for i, ch := range res.GetChanges() {
		if ch.GetAction() != got[i].action || ch.GetFileId() != got[i].file || ch.GetNamespaceId() != ns || ch.GetActorDeviceId() != dev {
			t.Fatalf("change %d: %v vs %v", i, ch, got[i])
		}
		switch ch.GetFileId() {
		case c:
			if !ch.GetDeleted() || ch.GetFile() != nil {
				t.Fatalf("purged copy: %v", ch)
			}
		case f:
			if ch.GetDeleted() || ch.GetFile().GetCurrentVersion() != 3 || ch.GetFile().GetParentId() != b.GetId() {
				t.Fatalf("f's current state: %v", ch)
			}
		}
	}
	if res.GetLastSeq() != res.GetChanges()[len(got)-1].GetSeq() {
		t.Fatalf("last_seq %d", res.GetLastSeq())
	}

	// Failed mutations leave no rows: one refused by validation, one rolled back after its row was written.
	if _, err := mkdir(t, tok, "", "a"); err == nil {
		t.Fatal("name taken: want an error")
	}
	_, err = filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: a.GetId(), NewParentId: b.GetId()}, tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_MOVE_CYCLE)
	boom := errors.New("boom")
	err = db.InTx(t.Context(), pool, func(q *db.Queries) error {
		if _, err := files.Changes(t.Context(), q, uuid(t, ns), []pgtype.UUID{uuid(t, a.GetId())}, "create", 0, pgtype.UUID{}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if n := len(changeLog(t, ns)); n != len(got) {
		t.Fatalf("failed mutations wrote rows: %d, want %d", n, len(got))
	}
}

func TestListChangesPaging(t *testing.T) {
	s, _, ns := session(t)
	tok := s.GetAccessToken()
	ids := make([]pgtype.UUID, 2500)
	for i := range ids {
		ids[i].Valid = true
		_, _ = rand.Read(ids[i].Bytes[:])
	}
	if _, err := db.New(pool).AppendChanges(t.Context(), db.AppendChangesParams{
		NamespaceID: uuid(t, ns), FileIds: ids, Action: "delete",
	}); err != nil {
		t.Fatal(err)
	}
	var since int64
	var sizes []int
	var more []bool
	var seen []string
	for range 4 {
		res, err := listChanges(t, syncc, tok, "", since, 0) // empty namespace: the root
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range res.GetChanges() {
			if ch.GetSeq() <= since || !ch.GetDeleted() || ch.GetFile() != nil || ch.GetActorDeviceId() != "" {
				t.Fatalf("change %v after %d", ch, since)
			}
			since = ch.GetSeq()
			seen = append(seen, ch.GetFileId())
		}
		if res.GetLastSeq() != since {
			t.Fatalf("last_seq %d, want %d", res.GetLastSeq(), since)
		}
		sizes, more = append(sizes, len(res.GetChanges())), append(more, res.GetHasMore())
		if !res.GetHasMore() {
			break
		}
	}
	if !slices.Equal(sizes, []int{1000, 1000, 500}) || !slices.Equal(more, []bool{true, true, false}) {
		t.Fatalf("pages %v, has_more %v", sizes, more)
	}
	for i, id := range ids {
		if seen[i] != id.String() {
			t.Fatalf("change %d is %s, want %s", i, seen[i], id)
		}
	}
	var cursor int64
	if err := pool.QueryRow(t.Context(), `SELECT last_seq FROM device_cursors WHERE device_id = $1 AND namespace_id = $2`,
		s.GetDeviceId(), ns).Scan(&cursor); err != nil || cursor != since {
		t.Fatalf("device cursor %d, want %d (%v)", cursor, since, err)
	}

	res, err := listChanges(t, syncc, tok, ns, 0, 7)
	if err != nil || len(res.GetChanges()) != 7 || !res.GetHasMore() {
		t.Fatalf("limit 7: %v", err)
	}
	if res, err = listChanges(t, syncc, tok, ns, 0, 5000); err != nil || len(res.GetChanges()) != 1000 {
		t.Fatalf("limit is capped at 1000: %v", err)
	}
	_, err = listChanges(t, syncc, tok, ns, -1, 0)
	wantCode(t, err, connect.CodeInvalidArgument)
}

type watchEvent struct {
	msg *v1.WatchChangesResponse
	err error
}

// watch opens a WatchChanges stream; events (and finally the stream's error) arrive on the channel.
func watch(t *testing.T, c syncvaultv1connect.SyncServiceClient, tok string, nss ...string) <-chan watchEvent {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ch := make(chan watchEvent, 16)
	st, err := c.WatchChanges(ctx, bearer(&v1.WatchChangesRequest{NamespaceIds: nss}, tok))
	if err != nil {
		ch <- watchEvent{err: err}
		close(ch)
		return ch
	}
	go func() {
		defer close(ch)
		defer func() { _ = st.Close() }()
		for st.Receive() {
			select {
			case ch <- watchEvent{msg: st.Msg()}:
			case <-ctx.Done():
				return
			}
		}
		select {
		case ch <- watchEvent{err: st.Err()}:
		case <-ctx.Done():
		}
	}()
	return ch
}

// waitFor returns the first event matching ok, failing the test after timeout or on a stream error.
func waitFor(t *testing.T, ch <-chan watchEvent, timeout time.Duration, ok func(*v1.WatchChangesResponse) bool) *v1.WatchChangesResponse {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case e, open := <-ch:
			if !open || e.err != nil {
				t.Fatalf("stream ended: %v", e.err)
			}
			if ok(e.msg) {
				return e.msg
			}
		case <-deadline:
			t.Fatalf("no matching event within %v", timeout)
		}
	}
}

// waitErr returns the stream's error, failing the test if it doesn't end within timeout.
func waitErr(t *testing.T, ch <-chan watchEvent, timeout time.Duration) error {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case e, open := <-ch:
			if !open {
				t.Fatal("stream closed without an error")
			}
			if e.err != nil {
				return e.err
			}
		case <-deadline:
			t.Fatalf("stream still open after %v", timeout)
		}
	}
}

func TestWatchFanOutAcrossInstances(t *testing.T) {
	s, _, ns := session(t)
	tok := s.GetAccessToken()
	onB := watch(t, syncB, tok) // all memberships: the root namespace
	first := waitFor(t, onB, 5*time.Second, func(m *v1.WatchChangesResponse) bool { return m.GetNamespaceId() == ns })
	explicit := watch(t, syncB, tok, ns)
	waitFor(t, explicit, 5*time.Second, func(m *v1.WatchChangesResponse) bool { return m.GetNamespaceId() == ns })

	start := time.Now()
	if _, err := mkdir(t, tok, "", "news"); err != nil { // on instance A
		t.Fatal(err)
	}
	newer := func(m *v1.WatchChangesResponse) bool { return m.GetNamespaceId() == ns && m.GetSeq() > first.GetSeq() }
	ev := waitFor(t, onB, 2*time.Second, newer)
	waitFor(t, explicit, 2*time.Second, newer)
	t.Logf("commit on A reached B in %v", time.Since(start))
	res, err := listChanges(t, syncB, tok, ns, first.GetSeq(), 0)
	if err != nil || len(res.GetChanges()) != 1 || res.GetLastSeq() != ev.GetSeq() {
		t.Fatalf("event seq %d, changes %v (%v)", ev.GetSeq(), res, err)
	}
	doUpload(t, tok, upload{name: "n.txt"}, []byte("uploaded"))
	waitFor(t, onB, 2*time.Second, func(m *v1.WatchChangesResponse) bool { return m.GetSeq() > ev.GetSeq() })

	// A client closing its stream is a normal end, not an error in the server log.
	ctx, cancel := context.WithCancel(t.Context())
	st, err := syncc.WatchChanges(ctx, bearer(&v1.WatchChangesRequest{}, tok))
	if err != nil || !st.Receive() {
		t.Fatalf("watch: %v", err)
	}
	cancel()
	time.Sleep(500 * time.Millisecond) // past instance A's 200 ms heartbeat
	if l := logsA.String(); strings.Contains(l, "context canceled") {
		t.Fatalf("closing a stream logged: %s", l)
	}

	// Non-members can neither watch nor list nor hash another user's namespace.
	other, _, _ := session(t)
	wantCode(t, waitErr(t, watch(t, syncB, other.GetAccessToken(), ns), 5*time.Second), connect.CodeNotFound)
	_, err = listChanges(t, syncc, other.GetAccessToken(), ns, 0, 0)
	wantCode(t, err, connect.CodeNotFound)
	_, err = syncc.GetTreeHash(t.Context(), bearer(&v1.GetTreeHashRequest{NamespaceId: ns}, other.GetAccessToken()))
	wantCode(t, err, connect.CodeNotFound)
}

func TestWatchHeartbeatPresenceAndRevocation(t *testing.T) {
	s1, email, _ := session(t)
	resetLimits(t)
	s2, err := login(t, email, "correct horse", device("macos"))
	if err != nil {
		t.Fatal(err)
	}
	onA := watch(t, syncc, s2.GetAccessToken())
	waitFor(t, onA, 5*time.Second, func(m *v1.WatchChangesResponse) bool { return m.GetHeartbeat() })
	c, err := vk.Client()
	if err != nil {
		t.Fatal(err)
	}
	ttl, err := c.Do(t.Context(), c.B().Ttl().Key("presence:device:"+s2.GetDeviceId()).Build()).AsInt64()
	if err != nil || ttl <= 0 || ttl > 60 {
		t.Fatalf("presence TTL %d (%v)", ttl, err)
	}

	// Instance B's heartbeat is an hour, so only the Valkey revocation event can close its stream in time.
	onB := watch(t, syncB, s2.GetAccessToken())
	waitFor(t, onB, 5*time.Second, func(m *v1.WatchChangesResponse) bool { return m.GetNamespaceId() != "" })
	if _, err := devc.RevokeDevice(t.Context(), bearer(&v1.RevokeDeviceRequest{DeviceId: s2.GetDeviceId()}, s1.GetAccessToken())); err != nil {
		t.Fatal(err)
	}
	wantCode(t, waitErr(t, onB, 2*time.Second), connect.CodeUnauthenticated)
	wantCode(t, waitErr(t, onA, 2*time.Second), connect.CodeUnauthenticated)
	wantCode(t, waitErr(t, watch(t, syncB, s2.GetAccessToken()), 5*time.Second), connect.CodeUnauthenticated)
}

// checkTree recomputes folder's Merkle hash from ListFolder (the brute force) and compares it, and each child,
// with GetTreeHash on client c.
func checkTree(t *testing.T, c syncvaultv1connect.SyncServiceClient, tok, ns, folder string) hashing.Hash {
	t.Helper()
	var entries []merkle.Entry
	var want []*v1.TreeEntry
	for _, e := range list(t, tok, folder).GetEntries() {
		var h hashing.Hash
		if e.GetIsDir() {
			h = checkTree(t, c, tok, ns, e.GetId())
		} else {
			var err error
			if h, err = hashing.Parse(e.GetContentHash()); err != nil {
				t.Fatal(err)
			}
		}
		entries = append(entries, merkle.Entry{Name: e.GetName(), IsDir: e.GetIsDir(), Hash: h})
		want = append(want, &v1.TreeEntry{Id: e.GetId(), Name: e.GetName(), IsDir: e.GetIsDir(), Hash: h.String()})
	}
	h := merkle.FolderHash(entries)
	res, err := c.GetTreeHash(t.Context(), bearer(&v1.GetTreeHashRequest{NamespaceId: ns, FolderId: folder}, tok))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.GetHash() != h.String() {
		t.Fatalf("folder %q: hash %s, brute force %s", folder, res.Msg.GetHash(), h)
	}
	slices.SortFunc(want, func(a, b *v1.TreeEntry) int { return strings.Compare(a.GetName(), b.GetName()) })
	got := res.Msg.GetChildren()
	if len(got) != len(want) {
		t.Fatalf("folder %q: %d children, want %d", folder, len(got), len(want))
	}
	for i := range want {
		if got[i].GetId() != want[i].GetId() || got[i].GetName() != want[i].GetName() || got[i].GetIsDir() != want[i].GetIsDir() || got[i].GetHash() != want[i].GetHash() {
			t.Fatalf("folder %q child %d: %v, want %v", folder, i, got[i], want[i])
		}
	}
	return h
}

func cached(t *testing.T, ns string) bool {
	t.Helper()
	c, err := vk.Client()
	if err != nil {
		t.Fatal(err)
	}
	n, err := c.Do(t.Context(), c.B().Exists().Key(realtime.MerkleKey(ns)).Build()).AsInt64()
	if err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func TestTreeHashMatchesBruteForce(t *testing.T) {
	s, _, ns := session(t)
	tok := s.GetAccessToken()
	rng := mrand.New(mrand.NewPCG(5, 7)) //nolint:gosec // a reproducible test tree, not a secret
	folders := []string{""}
	for i := range 12 {
		f, err := mkdir(t, tok, folders[rng.IntN(len(folders))], fmt.Sprintf("dir %d", i))
		if err != nil {
			t.Fatal(err)
		}
		folders = append(folders, f.GetId())
	}
	var fileIDs []string
	for i := range 15 {
		res, _ := doUpload(t, tok, upload{parent: folders[rng.IntN(len(folders))], name: fmt.Sprintf("file %d.txt", i)},
			fmt.Appendf(nil, "content %d %d", i, rng.Int()))
		fileIDs = append(fileIDs, res.GetFile().GetId())
	}
	if _, err := mkdir(t, tok, folders[1], "empty"); err != nil {
		t.Fatal(err)
	}

	root := checkTree(t, syncc, tok, ns, "")
	if !cached(t, ns) {
		t.Fatal("GetTreeHash should fill the cache")
	}
	checkTree(t, syncB, tok, ns, "") // the other instance, from the shared cache
	mutate := func(what string, fn func()) {
		t.Helper()
		fn()
		if cached(t, ns) {
			t.Fatalf("%s left the cache in place", what)
		}
		if h := checkTree(t, syncc, tok, ns, ""); h == root {
			t.Fatalf("%s did not change the root hash", what)
		} else {
			root = h
		}
	}
	mutate("upload", func() { doUpload(t, tok, upload{fileID: fileIDs[0], base: 1}, []byte("a new version")) })
	mutate("move", func() {
		if _, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: folders[5], NewParentId: "", NewName: "moved"}, tok)); err != nil {
			t.Fatal(err)
		}
	})
	mutate("delete", func() {
		if err := del(t, tok, folders[2], false); err != nil {
			t.Fatal(err)
		}
	})
	_, err := syncc.GetTreeHash(t.Context(), bearer(&v1.GetTreeHashRequest{NamespaceId: ns, FolderId: folders[2]}, tok))
	wantCode(t, err, connect.CodeNotFound) // in the trash
	_, err = syncc.GetTreeHash(t.Context(), bearer(&v1.GetTreeHashRequest{FolderId: fileIDs[1]}, tok))
	wantCode(t, err, connect.CodeNotFound) // a file, not a folder
}

// Compacts every namespace's log (a clock 91 days ahead), so it stays the last change-log test in this file.
func TestCompactionExpiresOldCursors(t *testing.T) {
	s, _, ns := session(t)
	tok := s.GetAccessToken()
	for _, name := range []string{"x", "y", "z"} {
		if _, err := mkdir(t, tok, "", name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := retention.RunOnce(t.Context(), pool, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := listChanges(t, syncc, tok, ns, 0, 0)
	if err != nil || len(res.GetChanges()) != 3 {
		t.Fatalf("young rows must stay: %v %v", res, err)
	}
	last := res.GetLastSeq()

	r, err := retention.RunOnce(t.Context(), pool, time.Now().Add(91*24*time.Hour))
	if err != nil || r.Changes < 3 {
		t.Fatalf("compaction: %+v %v", r, err)
	}
	for _, since := range []int64{0, last - 1} {
		_, err = listChanges(t, syncc, tok, ns, since, 0)
		wantReason(t, err, connect.CodeOutOfRange, v1.ErrorReason_ERROR_REASON_CURSOR_EXPIRED)
	}
	if res, err = listChanges(t, syncc, tok, ns, last, 0); err != nil || len(res.GetChanges()) != 0 || res.GetLastSeq() != last {
		t.Fatalf("an up-to-date cursor stays valid: %v %v", res, err)
	}
	// The stream still reports the namespace's latest seq with every row gone.
	waitFor(t, watch(t, syncc, tok, ns), 5*time.Second, func(m *v1.WatchChangesResponse) bool { return m.GetSeq() == last })
	if _, err := mkdir(t, tok, "", "after"); err != nil {
		t.Fatal(err)
	}
	if res, err = listChanges(t, syncc, tok, ns, last, 0); err != nil || len(res.GetChanges()) != 1 || res.GetChanges()[0].GetSeq() <= last {
		t.Fatalf("after compaction: %v %v", res, err)
	}
}
