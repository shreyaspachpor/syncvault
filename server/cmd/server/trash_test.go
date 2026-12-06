package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/retention"
)

// refsConsistent checks the GC invariant: every chunk's ref_count equals its rows in version_chunks.
func refsConsistent(t *testing.T, ns string) {
	t.Helper()
	var bad int
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*) FROM chunks c WHERE c.namespace_id = $1 AND c.ref_count <> (
			SELECT count(*) FROM version_chunks vc
			JOIN file_versions fv ON fv.id = vc.version_id JOIN files f ON f.id = fv.file_id
			WHERE f.namespace_id = c.namespace_id AND vc.chunk_hash = c.hash)`, ns).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	if bad != 0 {
		t.Fatalf("%d chunk ref_counts disagree with version_chunks", bad)
	}
}

func chunkRows(t *testing.T, ns string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM chunks WHERE namespace_id = $1`, ns).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func versions(t *testing.T, tok, fileID string) []*v1.FileVersion {
	t.Helper()
	res, err := filec.ListVersions(t.Context(), bearer(&v1.ListVersionsRequest{FileId: fileID}, tok))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.GetVersions()
}

func restoreVersion(t *testing.T, tok, fileID string, n int64) (*v1.RestoreVersionResponse, error) {
	t.Helper()
	res, err := filec.RestoreVersion(t.Context(), bearer(&v1.RestoreVersionRequest{FileId: fileID, VersionNo: n}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func trash(t *testing.T, tok string) map[string]*v1.TrashItem {
	t.Helper()
	res, err := filec.ListTrash(t.Context(), bearer(&v1.ListTrashRequest{}, tok))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*v1.TrashItem{}
	for _, it := range res.Msg.GetItems() {
		out[it.GetFile().GetName()] = it
	}
	return out
}

func del(t *testing.T, tok, id string, permanent bool) error {
	t.Helper()
	_, err := filec.Delete(t.Context(), bearer(&v1.DeleteRequest{FileId: id, Permanent: permanent}, tok))
	return err
}

func untrash(t *testing.T, tok, id string) (*v1.FileInfo, error) {
	t.Helper()
	res, err := filec.RestoreFromTrash(t.Context(), bearer(&v1.RestoreFromTrashRequest{FileId: id}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetFile(), nil
}

func TestRestoreVersionCopiesNoBytes(t *testing.T) {
	tok, ns := user(t)
	a, b := bytes.Repeat([]byte("first "), 100_000), bytes.Repeat([]byte("second"), 100_000)
	v1res, _ := doUpload(t, tok, upload{name: "v.txt"}, a)
	fid := v1res.GetFile().GetId()
	doUpload(t, tok, upload{fileID: fid, base: 1}, b)

	vs := versions(t, tok, fid)
	if len(vs) != 2 || vs[0].GetVersionNo() != 2 || vs[1].GetVersionNo() != 1 || vs[0].GetDeviceName() != "Test linux" {
		t.Fatalf("versions: %v", vs)
	}
	used, rows := usedBytes(t, ns), chunkRows(t, ns)

	res, err := restoreVersion(t, tok, fid, 1)
	if err != nil || res.GetVersionNo() != 3 || res.GetFile().GetCurrentVersion() != 3 {
		t.Fatalf("restore: %v %v", res, err)
	}
	if !bytes.Equal(download(t, tok, fid), a) {
		t.Fatal("restored content differs from version 1")
	}
	if usedBytes(t, ns) != used || chunkRows(t, ns) != rows {
		t.Fatal("restore stored new chunks")
	}
	if vs := versions(t, tok, fid); vs[0].GetOrigin() != "restore" || vs[0].GetContentHash() != vs[2].GetContentHash() {
		t.Fatalf("restored version: %v", vs[0])
	}
	refsConsistent(t, ns)

	_, err = restoreVersion(t, tok, fid, 99)
	wantCode(t, err, connect.CodeNotFound)
	dir, _ := mkdir(t, tok, "", "folder")
	_, err = restoreVersion(t, tok, dir.GetId(), 1)
	wantCode(t, err, connect.CodeInvalidArgument)
}

func TestTrashListRestoreAndPermanentDelete(t *testing.T) {
	tok, ns := user(t)
	docs, _ := mkdir(t, tok, "", "Docs")
	inner, _ := mkdir(t, tok, docs.GetId(), "inner")
	a, _ := doUpload(t, tok, upload{parent: inner.GetId(), name: "a.txt"}, []byte("aaa"))
	old, _ := doUpload(t, tok, upload{parent: docs.GetId(), name: "old.txt"}, []byte("old"))
	b, _ := doUpload(t, tok, upload{name: "b.txt"}, []byte("bbb"))

	for _, id := range []string{old.GetFile().GetId(), b.GetFile().GetId(), docs.GetId()} { // old.txt goes first, on its own
		if err := del(t, tok, id, false); err != nil {
			t.Fatal(err)
		}
	}
	tr := trash(t, tok)
	if len(tr) != 3 || tr["Docs"] == nil || tr["b.txt"] == nil || tr["old.txt"] == nil {
		t.Fatalf("trash should list only top-level items: %v", tr)
	}
	if tr["Docs"].GetOriginalPath() != "/" || tr["old.txt"].GetOriginalPath() != "/Docs" {
		t.Fatalf("original paths: %q %q", tr["Docs"].GetOriginalPath(), tr["old.txt"].GetOriginalPath())
	}
	if d := tr["Docs"].GetPurgeAt().AsTime().Sub(tr["Docs"].GetDeletedAt().AsTime()); d != files.TrashRetention {
		t.Fatalf("purge_at is %v after deleted_at", d)
	}

	// Restoring Docs brings back what was deleted with it, but not old.txt, deleted earlier.
	if _, err := untrash(t, tok, docs.GetId()); err != nil {
		t.Fatal(err)
	}
	if got := names(list(t, tok, inner.GetId()).GetEntries()); len(got) != 1 || got[0] != "a.txt" {
		t.Fatalf("inner after restore: %v", got)
	}
	if got := names(list(t, tok, docs.GetId()).GetEntries()); len(got) != 1 || got[0] != "inner" {
		t.Fatalf("Docs after restore: %v", got)
	}
	_, err := untrash(t, tok, docs.GetId())
	wantCode(t, err, connect.CodeFailedPrecondition) // not in the trash any more

	// old.txt's folder is deleted again, so old.txt comes back at the root.
	if err := del(t, tok, docs.GetId(), false); err != nil {
		t.Fatal(err)
	}
	if f, err := untrash(t, tok, old.GetFile().GetId()); err != nil || f.GetParentId() != "" || f.GetName() != "old.txt" {
		t.Fatalf("restore to root: %v %v", f, err)
	}

	// b.txt's name was taken while it was in the trash.
	doUpload(t, tok, upload{name: "B.TXT"}, []byte("new"))
	if f, err := untrash(t, tok, b.GetFile().GetId()); err != nil || !strings.HasPrefix(f.GetName(), "b (restored ") || !strings.HasSuffix(f.GetName(), ").txt") {
		t.Fatalf("restore with a name clash: %v %v", f, err)
	}

	// Permanent delete: only from the trash, and it releases the chunk references.
	err = del(t, tok, old.GetFile().GetId(), true)
	wantCode(t, err, connect.CodeFailedPrecondition)
	if err := del(t, tok, docs.GetId(), true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{docs.GetId(), inner.GetId(), a.GetFile().GetId()} {
		_, err := untrash(t, tok, id)
		wantCode(t, err, connect.CodeNotFound)
	}
	if len(trash(t, tok)) != 0 {
		t.Fatal("trash not empty")
	}
	var refs int
	if err := pool.QueryRow(t.Context(), `SELECT ref_count FROM chunks WHERE namespace_id = $1 AND hash = $2`,
		ns, hashing.Sum([]byte("aaa")).String()).Scan(&refs); err != nil || refs != 0 {
		t.Fatalf("a.txt's chunk: refs %d, %v", refs, err)
	}
	refsConsistent(t, ns)
}

func TestTrashAndVersionPermissions(t *testing.T) {
	owner, ns := user(t)
	f, _ := doUpload(t, owner, upload{name: "f.txt"}, []byte("one"))
	g, _ := doUpload(t, owner, upload{name: "g.txt"}, []byte("two"))
	if err := del(t, owner, g.GetFile().GetId(), false); err != nil {
		t.Fatal(err)
	}
	other, _, otherID := userWithID(t)
	_, err := filec.ListVersions(t.Context(), bearer(&v1.ListVersionsRequest{FileId: f.GetFile().GetId()}, other))
	wantCode(t, err, connect.CodeNotFound)
	_, err = untrash(t, other, g.GetFile().GetId())
	wantCode(t, err, connect.CodeNotFound)
	_, err = filec.ListTrash(t.Context(), bearer(&v1.ListTrashRequest{NamespaceId: ns}, other))
	wantCode(t, err, connect.CodeNotFound)

	if _, err := pool.Exec(t.Context(), `INSERT INTO namespace_members (namespace_id, user_id, role) VALUES ($1, $2, 'viewer')`, ns, otherID); err != nil {
		t.Fatal(err)
	}
	if len(versions(t, other, f.GetFile().GetId())) != 1 {
		t.Fatal("viewer can list versions")
	}
	_, err = restoreVersion(t, other, f.GetFile().GetId(), 1)
	wantCode(t, err, connect.CodePermissionDenied)
	_, err = untrash(t, other, g.GetFile().GetId())
	wantCode(t, err, connect.CodePermissionDenied)
	wantCode(t, del(t, other, g.GetFile().GetId(), true), connect.CodePermissionDenied)
}

// Runs last in the package: RunOnce with a clock 31 days ahead purges every test's trash.
func TestRetentionJob(t *testing.T) {
	tok, ns := user(t)
	a, b := []byte("version one"), []byte("the second version")
	res, _ := doUpload(t, tok, upload{name: "busy.txt"}, a)
	fid := res.GetFile().GetId()
	doUpload(t, tok, upload{fileID: fid, base: 1}, b)
	for range 51 { // 53 versions; only version 2 holds b's chunk
		if _, err := restoreVersion(t, tok, fid, 1); err != nil {
			t.Fatal(err)
		}
	}
	gone, _ := doUpload(t, tok, upload{name: "gone.txt"}, []byte("bye"))
	if err := del(t, tok, gone.GetFile().GetId(), false); err != nil {
		t.Fatal(err)
	}

	r, err := retention.RunOnce(t.Context(), pool, time.Now().Add(24*time.Hour))
	if err != nil || r.TrashItems != 0 || r.Versions != 0 {
		t.Fatalf("young data must stay: %+v %v", r, err)
	}
	r, err = retention.RunOnce(t.Context(), pool, time.Now().Add(31*24*time.Hour))
	if err != nil || r.TrashItems < 1 || r.Versions < 3 {
		t.Fatalf("old data must go: %+v %v", r, err)
	}
	vs := versions(t, tok, fid)
	if len(vs) != 50 || vs[0].GetVersionNo() != 53 || vs[49].GetVersionNo() != 4 {
		t.Fatalf("kept %d versions, %d..%d", len(vs), vs[0].GetVersionNo(), vs[len(vs)-1].GetVersionNo())
	}
	if !bytes.Equal(download(t, tok, fid), a) {
		t.Fatal("current version changed")
	}
	if len(trash(t, tok)) != 0 {
		t.Fatal("old trash survived")
	}
	var purged int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM change_log WHERE file_id = $1 AND action = 'delete' AND actor_device_id IS NULL`,
		gone.GetFile().GetId()).Scan(&purged); err != nil || purged != 1 {
		t.Fatalf("purge change rows: %d (%v)", purged, err)
	}
	var refs int
	if err := pool.QueryRow(t.Context(), `SELECT ref_count FROM chunks WHERE namespace_id = $1 AND size = $2`, ns, len(b)).Scan(&refs); err != nil || refs != 0 {
		t.Fatalf("pruned version's chunk: refs %d, %v", refs, err)
	}
	refsConsistent(t, ns)
}
