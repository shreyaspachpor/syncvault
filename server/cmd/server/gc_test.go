package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/prometheus/client_golang/prometheus/testutil"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/gc"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

func newGC(now time.Time) *gc.GC {
	g := &gc.GC{Pool: pool, Blob: testBlob, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ScrubSample: 100000}
	if !now.IsZero() {
		g.Now = func() time.Time { return now }
	}
	return g
}

func randomData(n int, seed uint8) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{seed, 'g', 'c'}).Read(b)
	return b
}

// chunkKeys lists the storage keys of the chunks the namespace has rows for.
func chunkKeys(t *testing.T, ns string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT storage_key FROM chunks WHERE namespace_id = $1 ORDER BY hash`, ns)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	return keys
}

func objectExists(t *testing.T, key string) bool {
	t.Helper()
	_, err := testBlob.Head(t.Context(), key)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// putObject overwrites an object through a presigned URL, as a client would.
func putObject(t *testing.T, key string, body []byte) {
	t.Helper()
	sum := sha256.Sum256(body)
	url, headers, err := testBlob.PresignPut(t.Context(), key, "raw", base64.StdEncoding.EncodeToString(sum[:]), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := put(t, &v1.ChunkUpload{Url: url, Headers: headers}, body); code != http.StatusOK {
		t.Fatalf("PUT %d", code)
	}
}

// purge trashes a file and then deletes it for good, which releases its chunk references.
func purge(t *testing.T, tok, id string) {
	t.Helper()
	if err := del(t, tok, id, false); err != nil {
		t.Fatal(err)
	}
	if err := del(t, tok, id, true); err != nil {
		t.Fatal(err)
	}
}

func TestGCSweepHonoursGraceReuseAndLock(t *testing.T) {
	tok, ns := user(t)
	data := randomData(3<<20, 1)
	res, _ := doUpload(t, tok, upload{name: "a.bin"}, data)
	keys := chunkKeys(t, ns)
	if len(keys) == 0 || usedBytes(t, ns) == 0 {
		t.Fatal("upload stored nothing")
	}
	purge(t, tok, res.GetFile().GetId())
	refsConsistent(t, ns)

	// Unreferenced but inside the grace period: kept, with bytes still counted.
	if _, err := newGC(time.Time{}).Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if chunkRows(t, ns) != len(keys) || !objectExists(t, keys[0]) || usedBytes(t, ns) == 0 {
		t.Fatal("chunks were deleted inside the grace period")
	}

	// Another server instance holds the GC lock: this one does nothing.
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock(hashtextextended('syncvault:gc', 0))`); err != nil {
		t.Fatal(err)
	}
	if _, err := newGC(time.Now().Add(25 * time.Hour)).Sweep(t.Context()); err != nil || chunkRows(t, ns) != len(keys) {
		t.Fatalf("sweep ran while the lock was held: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_unlock(hashtextextended('syncvault:gc', 0))`); err != nil {
		t.Fatal(err)
	}
	conn.Release()

	// Past the grace period but about to be reused: StartUpload restarts the grace, so the sweep leaves them.
	if _, err := pool.Exec(t.Context(), `UPDATE chunks SET last_referenced_at = now() - interval '30 hours' WHERE namespace_id = $1`, ns); err != nil {
		t.Fatal(err)
	}
	refs, _ := chunkRefs(data)
	start, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{Name: "b.bin", Size: int64(len(data)), Chunks: refs}, tok))
	if err != nil || len(start.Msg.GetMissing()) != 0 {
		t.Fatalf("start: %v, missing %d", err, len(start.Msg.GetMissing()))
	}
	before := testutil.ToFloat64(metrics.GCDeletedChunks)
	if _, err := newGC(time.Time{}).Sweep(t.Context()); err != nil || chunkRows(t, ns) != len(keys) || !objectExists(t, keys[0]) {
		t.Fatalf("a chunk about to be reused was swept: %v", err)
	}
	if _, err := upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: start.Msg.GetSessionId()}, tok)); err != nil {
		t.Fatal(err)
	}
	refsConsistent(t, ns)

	// Delete again and let the grace pass: rows and objects go, and used_bytes is given back.
	files := list(t, tok, "").GetEntries()
	purge(t, tok, files[0].GetId())
	n, err := newGC(time.Now().Add(25 * time.Hour)).Sweep(t.Context())
	if err != nil || n < int64(len(keys)) {
		t.Fatalf("sweep deleted %d, want >= %d: %v", n, len(keys), err)
	}
	if chunkRows(t, ns) != 0 || objectExists(t, keys[0]) || usedBytes(t, ns) != 0 {
		t.Fatalf("after sweep: %d rows, object %v, used %d", chunkRows(t, ns), objectExists(t, keys[0]), usedBytes(t, ns))
	}
	if d := testutil.ToFloat64(metrics.GCDeletedChunks) - before; d < float64(len(keys)) {
		t.Fatalf("gc_deleted_chunks_total grew by %v", d)
	}
}

func TestGCOrphanCleanup(t *testing.T) {
	tok, ns := user(t)
	doUpload(t, tok, upload{name: "keep.bin"}, randomData(1<<20, 2))
	live := chunkKeys(t, ns)[0]

	// An abandoned upload: an object in the namespace with no chunks row.
	orphan := ns + "/ab/" + strings.Repeat("ab", 32)
	if err := testBlob.Copy(t.Context(), live, orphan); err != nil {
		t.Fatal(err)
	}
	// A foreign key is never touched.
	foreign := "not-a-chunk/readme.txt"
	if err := testBlob.Copy(t.Context(), live, foreign); err != nil {
		t.Fatal(err)
	}

	if _, err := newGC(time.Time{}).Orphans(t.Context()); err != nil || !objectExists(t, orphan) {
		t.Fatalf("a young orphan was deleted: %v", err)
	}
	if _, err := newGC(time.Now().Add(49 * time.Hour)).Orphans(t.Context()); err != nil {
		t.Fatal(err)
	}
	if objectExists(t, orphan) || !objectExists(t, live) || !objectExists(t, foreign) {
		t.Fatalf("orphan %v, live %v, foreign %v", objectExists(t, orphan), objectExists(t, live), objectExists(t, foreign))
	}
	_ = testBlob.Delete(t.Context(), foreign)
}

func TestGCReclaimsDeletedAccountsChunks(t *testing.T) {
	s := register(t, newEmail(), "linux")
	tok := s.Msg.GetSession().GetAccessToken()
	var ns string
	if err := pool.QueryRow(t.Context(), `SELECT root_namespace_id::text FROM users WHERE id = $1`, s.Msg.GetSession().GetUserId()).Scan(&ns); err != nil {
		t.Fatal(err)
	}
	doUpload(t, tok, upload{name: "x.bin"}, randomData(1<<20, 3))
	keys := chunkKeys(t, ns)
	if _, err := acctc.DeleteAccount(t.Context(), bearer(&v1.DeleteAccountRequest{Password: "correct horse"}, tok)); err != nil {
		t.Fatal(err)
	}
	if !objectExists(t, keys[0]) {
		t.Fatal("deleting the account should leave chunk objects for GC")
	}
	if _, err := newGC(time.Now().Add(49 * time.Hour)).Orphans(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if objectExists(t, k) {
			t.Fatalf("object %s survived orphan cleanup", k)
		}
	}
}

func TestGCMarkSweepRepairsDrift(t *testing.T) {
	tok, ns := user(t)
	doUpload(t, tok, upload{name: "d.bin"}, randomData(3<<20, 4))
	doUpload(t, tok, upload{name: "e.bin"}, randomData(1<<20, 5))
	refsConsistent(t, ns)
	// One chunk counted too high, one too low.
	if _, err := pool.Exec(t.Context(), `
		UPDATE chunks SET ref_count = ref_count + 3 WHERE namespace_id = $1 AND hash = (SELECT min(hash) FROM chunks WHERE namespace_id = $1)`, ns); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
		UPDATE chunks SET ref_count = 0 WHERE namespace_id = $1 AND hash = (SELECT max(hash) FROM chunks WHERE namespace_id = $1)`, ns); err != nil {
		t.Fatal(err)
	}
	before := testutil.ToFloat64(metrics.GCDriftRepaired)
	d, err := newGC(time.Time{}).MarkSweep(t.Context())
	if err != nil || d.Found < 2 || d.Repaired < 2 {
		t.Fatalf("mark-sweep: %+v %v", d, err)
	}
	refsConsistent(t, ns)
	if got := testutil.ToFloat64(metrics.GCDriftRepaired) - before; got < 2 {
		t.Fatalf("drift metric grew by %v", got)
	}
	d, err = newGC(time.Time{}).MarkSweep(t.Context())
	if err != nil || d.Found != 0 {
		t.Fatalf("second mark-sweep still found drift: %+v %v", d, err)
	}
}

func TestScrubFindsCorruptAndMissingChunks(t *testing.T) {
	tok, ns := user(t)
	doUpload(t, tok, upload{name: "s.bin"}, randomData(6<<20, 6))
	keys := chunkKeys(t, ns)
	if len(keys) < 2 {
		t.Fatalf("want >= 2 chunks, got %d", len(keys))
	}
	base, err := newGC(time.Time{}).Scrub(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Flip the bytes of one chunk (same length), delete another.
	obj, _, err := testBlob.Get(t.Context(), keys[0])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(obj)
	_ = obj.Close()
	body[len(body)/2] ^= 0xff
	putObject(t, keys[0], bytes.Clone(body))
	if err := testBlob.Delete(t.Context(), keys[1]); err != nil {
		t.Fatal(err)
	}
	got, err := newGC(time.Time{}).Scrub(t.Context())
	if err != nil || got.Corrupt != base.Corrupt+1 || got.Missing != base.Missing+1 {
		t.Fatalf("scrub before %+v after %+v: %v", base, got, err)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	register(t, newEmail(), "linux")
	res, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	for _, want := range []string{`syncvault_rpc_duration_seconds_bucket{code="ok",procedure="/syncvault.v1.AuthService/Register"`,
		"syncvault_gc_deleted_chunks_total", "syncvault_watch_streams_open", "syncvault_quota_rejections_total", "syncvault_commit_conflicts_total",
		"syncvault_bytes_uploaded_total", "syncvault_scrub_chunks_total"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
}

// A chunk StartUpload reported as stored but the sweep deleted before the commit (here: a sweep clocked past the
// grace) must fail the commit, not leave a new version pointing at a missing object; a resumed upload succeeds.
// The commit's pre-check catches a sweep that finished first (FailedPrecondition); a sweep landing between that
// check and the commit's transaction is caught by LockRecordedChunks (Aborted), which this test cannot interleave.
func TestCommitFailsWhenGCTookAReportedChunk(t *testing.T) {
	tok, ns := user(t)
	data := randomData(2<<20, 7)
	res, _ := doUpload(t, tok, upload{name: "a.bin"}, data)
	purge(t, tok, res.GetFile().GetId())

	refs, stored := chunkRefs(data)
	start, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{Name: "b.bin", Size: int64(len(data)), Chunks: refs}, tok))
	if err != nil || len(start.Msg.GetMissing()) != 0 {
		t.Fatalf("start: %v, missing %d", err, len(start.Msg.GetMissing()))
	}
	if _, err := newGC(time.Now().Add(25 * time.Hour)).Sweep(t.Context()); err != nil || chunkRows(t, ns) != 0 {
		t.Fatalf("sweep: %v, %d rows left", err, chunkRows(t, ns))
	}
	sid := start.Msg.GetSessionId()
	_, err = upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: sid}, tok))
	if c := connect.CodeOf(err); c != connect.CodeAborted && c != connect.CodeFailedPrecondition {
		t.Fatalf("commit after the sweep: %v, want Aborted or FailedPrecondition", err)
	}
	if chunkRows(t, ns) != 0 {
		t.Fatal("the aborted commit recorded chunks")
	}

	s, err := upc.GetUploadSession(t.Context(), bearer(&v1.GetUploadSessionRequest{SessionId: sid}, tok))
	if err != nil || len(s.Msg.GetMissing()) == 0 {
		t.Fatalf("resume: %v, missing %d", err, len(s.Msg.GetMissing()))
	}
	for _, m := range s.Msg.GetMissing() {
		if code := put(t, m, stored[m.GetHash()]); code != http.StatusOK {
			t.Fatalf("PUT %s: %d", m.GetHash(), code)
		}
	}
	if _, err := upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: sid}, tok)); err != nil {
		t.Fatal(err)
	}
	refsConsistent(t, ns)
	for _, k := range chunkKeys(t, ns) {
		if !objectExists(t, k) {
			t.Fatalf("committed chunk %s has no object", k)
		}
	}
}

func gcCursor(t *testing.T, name string) string {
	t.Helper()
	var pos string
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT position FROM gc_cursors WHERE name = $1), '')`, name).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	return pos
}

func resetCursor(t *testing.T, name string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `DELETE FROM gc_cursors WHERE name = $1`, name); err != nil {
		t.Fatal(err)
	}
}

// Orphan cleanup walks the bucket a page at a time and resumes where the last run stopped.
func TestOrphanCleanupPagesAcrossRuns(t *testing.T) {
	tok, ns := user(t)
	doUpload(t, tok, upload{name: "keep.bin"}, randomData(1<<20, 7))
	live := chunkKeys(t, ns)[0]
	var orphans []string
	for i := range 7 {
		k := ns + "/ab/" + fmt.Sprintf("ab%062x", i)
		if err := testBlob.Copy(t.Context(), live, k); err != nil {
			t.Fatal(err)
		}
		orphans = append(orphans, k)
	}
	resetCursor(t, "orphans")
	t.Cleanup(func() { resetCursor(t, "orphans") })

	g := newGC(time.Now().Add(49 * time.Hour))
	g.Batch, g.OrphanPages = 3, 1
	if _, err := g.Orphans(t.Context()); err != nil {
		t.Fatal(err)
	}
	if gcCursor(t, "orphans") == "" {
		t.Fatal("one 3-key page should not reach the end of the bucket; cursor is empty")
	}
	left := func() (n int) {
		for _, k := range orphans {
			if objectExists(t, k) {
				n++
			}
		}
		return n
	}
	if left() < 4 {
		t.Fatalf("a 3-key page removed %d orphans", 7-left())
	}
	passes := 0
	for gcCursor(t, "orphans") != "" {
		if passes++; passes > 1000 {
			t.Fatal("the cursor never reached the end of the bucket")
		}
		if _, err := g.Orphans(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if left() != 0 || !objectExists(t, live) {
		t.Fatalf("after a full pass %d orphans remain, live object present: %v", left(), objectExists(t, live))
	}
}

// The scrubber walks the chunks table in key order across runs and covers every live chunk once per pass.
func TestScrubWalksTableAcrossRuns(t *testing.T) {
	tok, _ := user(t)
	doUpload(t, tok, upload{name: "w.bin"}, randomData(6<<20, 8))
	resetCursor(t, "scrub")
	t.Cleanup(func() { resetCursor(t, "scrub") })
	var live int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM chunks c JOIN namespaces n ON n.id = c.namespace_id WHERE c.ref_count > 0 AND NOT n.encrypted`).Scan(&live); err != nil || live < 3 {
		t.Fatalf("live chunks %d: %v", live, err)
	}
	g := newGC(time.Time{})
	g.ScrubSample = 2
	first, err := g.Scrub(t.Context())
	if err != nil || first.Checked != 2 || gcCursor(t, "scrub") == "" {
		t.Fatalf("first run %+v cursor %q: %v", first, gcCursor(t, "scrub"), err)
	}
	total := first.Checked
	for runs := 0; gcCursor(t, "scrub") != ""; runs++ {
		if runs > live {
			t.Fatal("the scrub cursor never wrapped")
		}
		r, err := g.Scrub(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		total += r.Checked
	}
	if total != live {
		t.Fatalf("one pass checked %d chunks, want %d", total, live)
	}
}
