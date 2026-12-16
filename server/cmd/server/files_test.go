package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// user registers a fresh account and returns its access token and root namespace id.
func user(t *testing.T) (string, string) {
	tok, ns, _ := userWithID(t)
	return tok, ns
}

func userWithID(t *testing.T) (string, string, string) {
	t.Helper()
	s := register(t, newEmail(), "linux").Msg.GetSession()
	var ns string
	if err := pool.QueryRow(t.Context(), `SELECT root_namespace_id::text FROM users WHERE id = $1`, s.GetUserId()).Scan(&ns); err != nil {
		t.Fatal(err)
	}
	return s.GetAccessToken(), ns, s.GetUserId()
}

func wantReason(t *testing.T, err error, code connect.Code, reason v1.ErrorReason) {
	t.Helper()
	wantCode(t, err, code)
	var ce *connect.Error
	if errors.As(err, &ce) {
		for _, d := range ce.Details() {
			if v, err := d.Value(); err == nil {
				if ed, ok := v.(*v1.ErrorDetail); ok && ed.GetReason() == reason {
					return
				}
			}
		}
	}
	t.Fatalf("reason %v missing from %v", reason, err)
}

func mkdir(t *testing.T, tok, parent, name string) (*v1.FileInfo, error) {
	t.Helper()
	res, err := filec.CreateFolder(t.Context(), bearer(&v1.CreateFolderRequest{ParentId: parent, Name: name}, tok))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetFolder(), nil
}

func list(t *testing.T, tok, folder string) *v1.ListFolderResponse {
	t.Helper()
	res, err := filec.ListFolder(t.Context(), bearer(&v1.ListFolderRequest{FolderId: folder}, tok))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func names(entries []*v1.FileInfo) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.GetName()
	}
	return out
}

// chunkRefs chunks data the way clients do: FastCDC, zstd when it saves 5%, SHA-256 of the stored bytes.
func chunkRefs(data []byte) ([]*v1.ChunkRef, map[string][]byte) {
	var refs []*v1.ChunkRef
	stored := map[string][]byte{}
	for _, c := range chunker.Split(data) {
		body, enc := compress.Encode(data[c.Offset : c.Offset+int64(c.Length)])
		sum := sha256.Sum256(body)
		refs = append(refs, &v1.ChunkRef{Hash: c.Hash.String(), Size: int64(c.Length), Encoding: enc,
			StoredSize: int64(len(body)), ChecksumSha256: base64.StdEncoding.EncodeToString(sum[:])})
		stored[c.Hash.String()] = body
	}
	return refs, stored
}

func put(t *testing.T, u *v1.ChunkUpload, body []byte) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, u.GetUrl(), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range u.GetHeaders() {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

type upload struct {
	parent, name, fileID, ns string
	base                     int64
}

// doUpload runs StartUpload, PUTs every missing chunk and commits; it returns the commit and the missing count.
func doUpload(t *testing.T, tok string, u upload, data []byte) (*v1.CommitUploadResponse, int) {
	t.Helper()
	refs, stored := chunkRefs(data)
	start, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{
		NamespaceId: u.ns, ParentId: u.parent, Name: u.name, FileId: u.fileID, BaseVersion: u.base, Size: int64(len(data)), Chunks: refs,
	}, tok))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for _, m := range start.Msg.GetMissing() {
		if code := put(t, m, stored[m.GetHash()]); code != http.StatusOK {
			t.Fatalf("PUT %s: %d", m.GetHash(), code)
		}
	}
	res, err := upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: start.Msg.GetSessionId()}, tok))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return res.Msg, len(start.Msg.GetMissing())
}

// download fetches a file through its download plan, verifying every chunk's BLAKE3 hash.
func download(t *testing.T, tok, fileID string) []byte {
	t.Helper()
	plan, err := filec.GetDownloadPlan(t.Context(), bearer(&v1.GetDownloadPlanRequest{FileId: fileID}, tok))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	var out []byte
	for _, c := range plan.Msg.GetChunks() {
		res, err := http.Get(c.GetUrl()) //nolint:noctx // test helper
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET chunk: %d", res.StatusCode)
		}
		plain, err := compress.Decode(body, res.Header.Get("X-Amz-Meta-Enc"))
		if err != nil {
			t.Fatal(err)
		}
		if hashing.Sum(plain).String() != c.GetHash() || int64(len(plain)) != c.GetLength() {
			t.Fatal("chunk failed verification")
		}
		out = append(out, plain...)
	}
	return out
}

func usedBytes(t *testing.T, ns string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), `SELECT u.used_bytes FROM users u JOIN namespaces n ON n.owner_id = u.id WHERE n.id = $1`, ns).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFolderOperations(t *testing.T) {
	tok, _ := user(t)
	docs, err := mkdir(t, tok, "", "Docs")
	if err != nil {
		t.Fatal(err)
	}
	_, err = mkdir(t, tok, "", "docs")
	wantReason(t, err, connect.CodeAlreadyExists, v1.ErrorReason_ERROR_REASON_NAME_TAKEN)
	for _, bad := range []string{"", ".", "..", "a/b", "nul\x00", strings.Repeat("x", 256)} {
		_, err = mkdir(t, tok, "", bad)
		wantReason(t, err, connect.CodeInvalidArgument, v1.ErrorReason_ERROR_REASON_NAME_INVALID)
	}
	cafe, err := mkdir(t, tok, docs.GetId(), "Café") // NFD input is stored as NFC
	if err != nil || cafe.GetName() != "Café" {
		t.Fatalf("NFC: %q %v", cafe.GetName(), err)
	}
	_, err = mkdir(t, tok, docs.GetId(), "CAFÉ")
	wantReason(t, err, connect.CodeAlreadyExists, v1.ErrorReason_ERROR_REASON_NAME_TAKEN)

	l := list(t, tok, docs.GetId())
	if got := names(l.GetEntries()); len(got) != 1 || got[0] != "Café" {
		t.Fatalf("entries %v", got)
	}
	if p := names(l.GetPath()); len(p) != 1 || p[0] != "Docs" {
		t.Fatalf("breadcrumbs %v", p)
	}

	ren, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: docs.GetId(), NewName: "Papers"}, tok))
	if err != nil || ren.Msg.GetFile().GetName() != "Papers" {
		t.Fatalf("rename: %v", err)
	}
	_, err = filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: docs.GetId(), NewParentId: cafe.GetId()}, tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_MOVE_CYCLE) // into its own subtree
	if _, err := filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: cafe.GetId()}, tok)); err != nil {
		t.Fatalf("move to root: %v", err)
	}
	if got := names(list(t, tok, "").GetEntries()); len(got) != 2 || got[0] != "Café" || got[1] != "Papers" {
		t.Fatalf("root %v", got)
	}

	inner, err := mkdir(t, tok, docs.GetId(), "inner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := filec.Delete(t.Context(), bearer(&v1.DeleteRequest{FileId: docs.GetId()}, tok)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{docs.GetId(), inner.GetId()} { // the whole subtree is gone
		_, err = filec.Stat(t.Context(), bearer(&v1.StatRequest{FileId: id}, tok))
		wantCode(t, err, connect.CodeNotFound)
	}
	if _, err := mkdir(t, tok, "", "Papers"); err != nil {
		t.Fatalf("a deleted name is free again: %v", err)
	}
}

func TestIdempotencyKey(t *testing.T) {
	tok, _ := user(t)
	req := &v1.CreateFolderRequest{Name: "Once", IdempotencyKey: "k1"}
	a, err := filec.CreateFolder(t.Context(), bearer(req, tok))
	if err != nil {
		t.Fatal(err)
	}
	b, err := filec.CreateFolder(t.Context(), bearer(req, tok))
	if err != nil || b.Msg.GetFolder().GetId() != a.Msg.GetFolder().GetId() {
		t.Fatalf("retry: %v", err)
	}
	_, err = filec.Delete(t.Context(), bearer(&v1.DeleteRequest{FileId: a.Msg.GetFolder().GetId(), IdempotencyKey: "k1"}, tok))
	wantCode(t, err, connect.CodeInvalidArgument)
}

func TestUploadDownloadDedupAndConflicts(t *testing.T) {
	tok, ns := user(t)
	data := chunker.GoldenInput(7, 3<<20)
	first, missing := doUpload(t, tok, upload{name: "report.pdf"}, data)
	if first.GetVersionNo() != 1 || first.GetConflictedCopy() || missing != len(chunker.Split(data)) {
		t.Fatalf("first upload: %+v missing=%d", first, missing)
	}
	if !bytes.Equal(download(t, tok, first.GetFile().GetId()), data) {
		t.Fatal("download differs")
	}
	_, stored := chunkRefs(data)
	var want int64
	for _, b := range stored {
		want += int64(len(b))
	}
	if got := usedBytes(t, ns); got != want {
		t.Fatalf("used_bytes %d, want %d", got, want)
	}

	copyRes, missing := doUpload(t, tok, upload{name: "copy.pdf"}, data)
	if missing != 0 || usedBytes(t, ns) != want {
		t.Fatalf("dedup: missing=%d used=%d", missing, usedBytes(t, ns))
	}
	if !bytes.Equal(download(t, tok, copyRes.GetFile().GetId()), data) {
		t.Fatal("dedup download differs")
	}

	edited := append(bytes.Clone(data[:1<<20]), data...)
	v2, _ := doUpload(t, tok, upload{fileID: first.GetFile().GetId(), base: 1}, edited)
	if v2.GetVersionNo() != 2 || v2.GetConflictedCopy() || v2.GetFile().GetId() != first.GetFile().GetId() {
		t.Fatalf("v2: %+v", v2)
	}
	stale, _ := doUpload(t, tok, upload{fileID: first.GetFile().GetId(), base: 1}, []byte("stale edit"))
	if !stale.GetConflictedCopy() || !strings.HasPrefix(stale.GetFile().GetName(), "report (conflicted copy from Test linux ") ||
		!strings.HasSuffix(stale.GetFile().GetName(), ").pdf") {
		t.Fatalf("stale edit: %+v", stale.GetFile())
	}
	taken, _ := doUpload(t, tok, upload{name: "REPORT.pdf"}, []byte("other"))
	if !taken.GetConflictedCopy() || !strings.HasPrefix(taken.GetFile().GetName(), "REPORT (conflicted copy") {
		t.Fatalf("name taken: %+v", taken.GetFile())
	}
	if !bytes.Equal(download(t, tok, first.GetFile().GetId()), edited) {
		t.Fatal("the original keeps version 2")
	}

	empty, _ := doUpload(t, tok, upload{name: "empty.txt"}, nil)
	if empty.GetFile().GetSize() != 0 || len(download(t, tok, empty.GetFile().GetId())) != 0 {
		t.Fatal("empty file")
	}
}

func TestCommitIsIdempotentAndChecksumsAreEnforced(t *testing.T) {
	tok, _ := user(t)
	data := []byte("small file, one chunk")
	refs, stored := chunkRefs(data)
	start, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{Name: "a.txt", Size: int64(len(data)), Chunks: refs}, tok))
	if err != nil {
		t.Fatal(err)
	}
	m := start.Msg.GetMissing()[0]
	if code := put(t, m, []byte("corrupted in transit!")); code == http.StatusOK {
		t.Fatal("store accepted a body that does not match the checksum")
	}
	commit := bearer(&v1.CommitUploadRequest{SessionId: start.Msg.GetSessionId()}, tok)
	_, err = upc.CommitUpload(t.Context(), commit)
	wantCode(t, err, connect.CodeFailedPrecondition)
	sess, err := upc.GetUploadSession(t.Context(), bearer(&v1.GetUploadSessionRequest{SessionId: start.Msg.GetSessionId()}, tok))
	if err != nil || len(sess.Msg.GetMissing()) != 1 {
		t.Fatalf("resume: %v", err)
	}
	if code := put(t, sess.Msg.GetMissing()[0], stored[m.GetHash()]); code != http.StatusOK {
		t.Fatalf("PUT: %d", code)
	}
	a, err := upc.CommitUpload(t.Context(), commit)
	if err != nil {
		t.Fatal(err)
	}
	b, err := upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: start.Msg.GetSessionId()}, tok))
	if err != nil || b.Msg.GetFile().GetId() != a.Msg.GetFile().GetId() || b.Msg.GetVersionNo() != 1 {
		t.Fatalf("second commit: %v", err)
	}
	var versions int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM file_versions WHERE file_id = $1`, a.Msg.GetFile().GetId()).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("versions = %d %v", versions, err)
	}

	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{Name: "b.txt", Size: int64(len(data)) + 1, Chunks: refs}, tok))
	wantCode(t, err, connect.CodeInvalidArgument) // sizes do not add up
}

func TestOtherUsersAndViewers(t *testing.T) {
	owner, ns := user(t)
	f, _ := doUpload(t, owner, upload{name: "secret.txt"}, []byte("for my eyes"))
	other, _, otherID := userWithID(t)

	_, err := filec.Stat(t.Context(), bearer(&v1.StatRequest{FileId: f.GetFile().GetId()}, other))
	wantCode(t, err, connect.CodeNotFound)
	_, err = filec.GetDownloadPlan(t.Context(), bearer(&v1.GetDownloadPlanRequest{FileId: f.GetFile().GetId()}, other))
	wantCode(t, err, connect.CodeNotFound)
	_, err = filec.ListFolder(t.Context(), bearer(&v1.ListFolderRequest{NamespaceId: ns}, other))
	wantCode(t, err, connect.CodeNotFound)
	_, err = filec.Delete(t.Context(), bearer(&v1.DeleteRequest{FileId: f.GetFile().GetId()}, other))
	wantCode(t, err, connect.CodeNotFound)

	// Make the other user a viewer of the owner's namespace (sharing itself arrives in CP8).
	if _, err := pool.Exec(t.Context(), `INSERT INTO namespace_members (namespace_id, user_id, role) VALUES ($1, $2, 'viewer')`, ns, otherID); err != nil {
		t.Fatal(err)
	}
	l, err := filec.ListFolder(t.Context(), bearer(&v1.ListFolderRequest{NamespaceId: ns}, other))
	if err != nil || len(l.Msg.GetEntries()) != 1 {
		t.Fatalf("viewer list: %v", err)
	}
	if string(download(t, other, f.GetFile().GetId())) != "for my eyes" {
		t.Fatal("viewer download")
	}
	_, err = filec.CreateFolder(t.Context(), bearer(&v1.CreateFolderRequest{NamespaceId: ns, Name: "x"}, other))
	wantCode(t, err, connect.CodePermissionDenied)
	_, err = filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: f.GetFile().GetId(), NewName: "y"}, other))
	wantCode(t, err, connect.CodePermissionDenied)
	refs, _ := chunkRefs([]byte("z"))
	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: "z", Size: 1, Chunks: refs}, other))
	wantCode(t, err, connect.CodePermissionDenied)
}

// S4: moves racing to make a cycle, from several devices at once. The namespace tree lock orders them, so for
// each ring exactly one Move is dropped with MOVE_CYCLE and the parent links never form a loop.
func TestConcurrentMovesNeverMakeACycle(t *testing.T) {
	tok, _ := user(t)
	for round, n := range []int{2, 2, 3, 3, 4} {
		ring := make([]*v1.FileInfo, n)
		for i := range ring {
			f, err := mkdir(t, tok, "", fmt.Sprintf("r%d-f%d", round, i))
			if err != nil {
				t.Fatal(err)
			}
			ring[i] = f
		}
		errs := make([]error, n)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range ring { // folder i moves into folder i+1: together a cycle
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = filec.Move(t.Context(), bearer(&v1.MoveRequest{FileId: ring[i].GetId(), NewParentId: ring[(i+1)%n].GetId()}, tok))
			}()
		}
		close(start)
		wg.Wait()
		var dropped int
		for _, err := range errs {
			if err != nil {
				wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_MOVE_CYCLE)
				dropped++
			}
		}
		if dropped != 1 {
			t.Fatalf("ring of %d: %d moves dropped, want exactly 1 (%v)", n, dropped, errs)
		}
		// Every folder still reaches the top of the namespace.
		for _, f := range ring {
			cur := f.GetId()
			for hops := 0; cur != ""; hops++ {
				if hops > n {
					t.Fatalf("ring of %d: parent links loop from %s", n, f.GetName())
				}
				st, err := filec.Stat(t.Context(), bearer(&v1.StatRequest{FileId: cur}, tok))
				if err != nil {
					t.Fatal(err)
				}
				cur = st.Msg.GetFile().GetParentId()
			}
		}
	}
}
