package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shreyaspachpor/syncvault/pkg/names"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/localdb"
	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/pkg/merkle"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// fakeClock only moves when told to; After fires at once and advances it, so retries never block.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.Advance(d)
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

// fakeServer is an in-memory server with the semantics the engine relies on: versions, conflicted copies on
// stale commits, chunk dedup, a change log carrying current state, and Merkle tree hashes.
type fakeServer struct {
	mu       sync.Mutex
	clock    *fakeClock
	files    map[string]*fakeFile
	blobs    map[string][]byte
	encs     map[string]string
	sessions map[string]*fakeSession
	log      []*v1.Change
	ids      int
	puts     int // chunk PUTs, for delta checks
}

type fakeFile struct {
	info    *v1.FileInfo
	deleted bool
	chunks  []*v1.ChunkRef
}

type fakeSession struct {
	req    *v1.StartUploadRequest
	device string
	result *v1.CommitUploadResponse
}

func newFakeServer(c *fakeClock) *fakeServer {
	return &fakeServer{clock: c, files: map[string]*fakeFile{}, blobs: map[string][]byte{}, encs: map[string]string{},
		sessions: map[string]*fakeSession{}}
}

func (s *fakeServer) id(prefix string) string {
	s.ids++
	return fmt.Sprintf("%s%04d", prefix, s.ids)
}

func (s *fakeServer) record(f *fakeFile, action string, version int64, device string) {
	s.log = append(s.log, &v1.Change{Seq: int64(len(s.log) + 1), FileId: f.info.GetId(), Action: action, VersionNo: version, ActorDeviceId: device})
}

func (s *fakeServer) seq() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.log))
}

func (s *fakeServer) child(parentID, name string) *fakeFile {
	for _, f := range s.files {
		if !f.deleted && f.info.GetParentId() == parentID && f.info.GetName() == name {
			return f
		}
	}
	return nil
}

func (s *fakeServer) children(parentID string) []*fakeFile {
	var out []*fakeFile
	for _, f := range s.files {
		if !f.deleted && f.info.GetParentId() == parentID {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b *fakeFile) int { return strings.Compare(a.info.GetName(), b.info.GetName()) })
	return out
}

func notFound() error { return connect.NewError(connect.CodeNotFound, errors.New("not found")) }

// fakeAPI is one device's connection to a fakeServer.
type fakeAPI struct {
	s      *fakeServer
	device string
}

func (a fakeAPI) ListFolder(_ context.Context, folderID string) ([]*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	var out []*v1.FileInfo
	for _, f := range a.s.children(folderID) {
		out = append(out, f.info)
	}
	return out, nil
}

func (a fakeAPI) Stat(_ context.Context, id string) (*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted {
		return nil, notFound()
	}
	return f.info, nil
}

func (a fakeAPI) CreateFolder(_ context.Context, parentID, name string) (*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if a.s.child(parentID, name) != nil {
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("name taken"))
	}
	f := &fakeFile{info: &v1.FileInfo{Id: a.s.id("d"), NamespaceId: "ns", ParentId: parentID, Name: name, IsDir: true}}
	a.s.files[f.info.Id] = f
	a.s.record(f, "create", 0, a.device)
	return f.info, nil
}

func (a fakeAPI) Delete(_ context.Context, id string) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted {
		return notFound()
	}
	var del func(f *fakeFile)
	del = func(f *fakeFile) {
		for _, c := range a.s.children(f.info.GetId()) {
			del(c)
		}
		f.deleted = true
		a.s.record(f, "delete", 0, a.device)
	}
	del(f)
	return nil
}

func (a fakeAPI) GetDownloadPlan(_ context.Context, id string) (*v1.GetDownloadPlanResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted || f.info.GetIsDir() {
		return nil, notFound()
	}
	out := &v1.GetDownloadPlanResponse{File: f.info, VersionNo: f.info.GetCurrentVersion()}
	var off int64
	for _, c := range f.chunks {
		out.Chunks = append(out.Chunks, &v1.ChunkDownload{Hash: c.GetHash(), Offset: off, Length: c.GetSize(),
			Encoding: c.GetEncoding(), Url: "blob://" + c.GetHash()})
		off += c.GetSize()
	}
	return out, nil
}

func (a fakeAPI) StartUpload(_ context.Context, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if m.GetFileId() != "" {
		if f, ok := a.s.files[m.GetFileId()]; !ok || f.deleted {
			return nil, notFound()
		}
	}
	sid := a.s.id("s")
	a.s.sessions[sid] = &fakeSession{req: m, device: a.device}
	return &v1.StartUploadResponse{SessionId: sid, Missing: a.s.missing(m.GetChunks())}, nil
}

func (s *fakeServer) missing(refs []*v1.ChunkRef) []*v1.ChunkUpload {
	var out []*v1.ChunkUpload
	seen := map[string]bool{}
	for _, c := range refs {
		if _, ok := s.blobs[c.GetHash()]; !ok && !seen[c.GetHash()] {
			seen[c.GetHash()] = true
			out = append(out, &v1.ChunkUpload{Hash: c.GetHash(), Url: "blob://" + c.GetHash(), Headers: map[string]string{"enc": c.GetEncoding()}})
		}
	}
	return out
}

func (a fakeAPI) GetUploadSession(_ context.Context, id string) (*v1.GetUploadSessionResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	sess, ok := a.s.sessions[id]
	if !ok {
		return nil, notFound()
	}
	if sess.result != nil {
		return &v1.GetUploadSessionResponse{SessionId: id, Status: "committed"}, nil
	}
	return &v1.GetUploadSessionResponse{SessionId: id, Status: "open", Missing: a.s.missing(sess.req.GetChunks())}, nil
}

func (a fakeAPI) CommitUpload(_ context.Context, id string) (*v1.CommitUploadResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	sess, ok := a.s.sessions[id]
	if !ok {
		return nil, notFound()
	}
	if sess.result != nil {
		return sess.result, nil
	}
	m := sess.req
	if len(a.s.missing(m.GetChunks())) > 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("chunks missing"))
	}
	var hs []chunker.Chunk
	for _, c := range m.GetChunks() {
		h, _ := hashing.Parse(c.GetHash())
		hs = append(hs, chunker.Chunk{Hash: h})
	}
	conflictCopy := func(parentID, name string) *fakeFile {
		for n := 1; ; n++ {
			cn := names.Conflict(name, sess.device, a.s.clock.Now(), n)
			if a.s.child(parentID, cn) == nil {
				f := &fakeFile{info: &v1.FileInfo{Id: a.s.id("f"), NamespaceId: "ns", ParentId: parentID, Name: cn}}
				a.s.files[f.info.Id] = f
				return f
			}
		}
	}
	var target *fakeFile
	conflict := false
	if m.GetFileId() != "" {
		f := a.s.files[m.GetFileId()]
		switch {
		case f.deleted:
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("deleted"))
		case f.info.GetCurrentVersion() == m.GetBaseVersion():
			target = f
		default:
			target, conflict = conflictCopy(f.info.GetParentId(), f.info.GetName()), true
		}
	} else if a.s.child(m.GetParentId(), m.GetName()) == nil {
		target = &fakeFile{info: &v1.FileInfo{Id: a.s.id("f"), NamespaceId: "ns", ParentId: m.GetParentId(), Name: m.GetName()}}
		a.s.files[target.info.Id] = target
	} else {
		target, conflict = conflictCopy(m.GetParentId(), m.GetName()), true
	}
	target.chunks = m.GetChunks()
	target.info.Size = m.GetSize()
	target.info.CurrentVersion++
	target.info.ContentHash = chunker.ContentHash(hs).String()
	action := "update"
	if target.info.CurrentVersion == 1 {
		action = "create"
	}
	a.s.record(target, action, target.info.CurrentVersion, a.device)
	sess.result = &v1.CommitUploadResponse{File: target.info, VersionNo: target.info.CurrentVersion, ConflictedCopy: conflict}
	return sess.result, nil
}

func (a fakeAPI) ListChanges(_ context.Context, since int64) (*v1.ListChangesResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	out := &v1.ListChangesResponse{LastSeq: since}
	for _, c := range a.s.log[since:] {
		f := a.s.files[c.GetFileId()]
		cc := &v1.Change{Seq: c.GetSeq(), FileId: c.GetFileId(), Action: c.GetAction(), VersionNo: c.GetVersionNo(),
			File: f.info, Deleted: f.deleted}
		out.Changes = append(out.Changes, cc)
		out.LastSeq = c.GetSeq()
	}
	return out, nil
}

func (a fakeAPI) WatchChanges(ctx context.Context, _ func(*v1.WatchChangesResponse)) error {
	<-ctx.Done()
	return ctx.Err()
}

func (a fakeAPI) GetTreeHash(_ context.Context, folderID string) (*v1.GetTreeHashResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	var hashOf func(f *fakeFile) hashing.Hash
	list := func(id string) ([]*v1.TreeEntry, []merkle.Entry) {
		var te []*v1.TreeEntry
		var me []merkle.Entry
		for _, c := range a.s.children(id) {
			h := hashOf(c)
			te = append(te, &v1.TreeEntry{Id: c.info.GetId(), Name: c.info.GetName(), IsDir: c.info.GetIsDir(), Hash: h.String()})
			me = append(me, merkle.Entry{Name: c.info.GetName(), IsDir: c.info.GetIsDir(), Hash: h})
		}
		return te, me
	}
	hashOf = func(f *fakeFile) hashing.Hash {
		if !f.info.GetIsDir() {
			h, _ := hashing.Parse(f.info.GetContentHash())
			return h
		}
		_, me := list(f.info.GetId())
		return merkle.FolderHash(me)
	}
	te, me := list(folderID)
	return &v1.GetTreeHashResponse{Hash: merkle.FolderHash(me).String(), Children: te}, nil
}

func (a fakeAPI) PutBlob(_ context.Context, url string, headers map[string]string, body []byte) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	h := strings.TrimPrefix(url, "blob://")
	a.s.blobs[h], a.s.encs[h] = slices.Clone(body), headers["enc"]
	a.s.puts++
	return nil
}

func (a fakeAPI) GetBlob(_ context.Context, url string) ([]byte, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	b, ok := a.s.blobs[strings.TrimPrefix(url, "blob://")]
	if !ok {
		return nil, notFound()
	}
	return slices.Clone(b), nil
}

// device is one engine on its own in-memory disk.
type device struct {
	t   *testing.T
	e   *Engine
	fs  *MemFS
	db  *localdb.DB
	api *countingAPI
}

// countingAPI records the calls a device makes (the determinism trace).
type countingAPI struct {
	fakeAPI
	mu    sync.Mutex
	calls []string
}

func (c *countingAPI) note(s string) {
	c.mu.Lock()
	c.calls = append(c.calls, s)
	c.mu.Unlock()
}

func (c *countingAPI) StartUpload(ctx context.Context, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error) {
	c.note("StartUpload " + m.GetName())
	return c.fakeAPI.StartUpload(ctx, m)
}

func (c *countingAPI) GetDownloadPlan(ctx context.Context, id string) (*v1.GetDownloadPlanResponse, error) {
	c.note("GetDownloadPlan " + id)
	return c.fakeAPI.GetDownloadPlan(ctx, id)
}

func (c *countingAPI) Delete(ctx context.Context, id string) error {
	c.note("Delete " + id)
	return c.fakeAPI.Delete(ctx, id)
}

func (c *countingAPI) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, s := range c.calls {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func newDevice(t *testing.T, s *fakeServer, name string) *device {
	t.Helper()
	db, err := localdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mfs := NewMemFS(s.clock.Now)
	a := &countingAPI{fakeAPI: fakeAPI{s: s, device: name}}
	e, err := New(Config{Root: "/sync", StateDir: "/state", DeviceID: name, DeviceName: name},
		Deps{FS: mfs, Clock: s.clock, API: a, Store: db, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return &device{t: t, e: e, fs: mfs, db: db, api: a}
}

func (d *device) write(rel, content string) {
	d.t.Helper()
	d.e.clock.(*fakeClock).Advance(time.Second) // distinct mtimes
	_ = d.fs.MkdirAll(path.Join("/sync", path.Dir(rel)))
	f, err := d.fs.Create(path.Join("/sync", rel))
	if err != nil {
		d.t.Fatal(err)
	}
	_, _ = f.Write([]byte(content))
	_ = f.Close()
	d.e.NotifyLocal(rel)
}

func (d *device) read(rel string) (string, bool) {
	f, err := d.fs.Open(path.Join("/sync", rel))
	if err != nil {
		return "", false
	}
	b, _ := io.ReadAll(f)
	return string(b), true
}

// tree lists every file under the root as path=content, skipping .syncvault.
func (d *device) tree() []string {
	var out []string
	var walk func(dir string)
	walk = func(dir string) {
		des, _ := d.fs.ReadDir(path.Join("/sync", dir))
		for _, de := range des {
			p := path.Join(dir, de.Name())
			if p == ".syncvault" {
				continue
			}
			if de.IsDir() {
				out = append(out, p+"/")
				walk(p)
				continue
			}
			c, _ := d.read(p)
			out = append(out, p+"="+c)
		}
	}
	walk("")
	return out
}

// settle steps every device, telling each about new server seqs, until none makes progress.
func settle(t *testing.T, s *fakeServer, ds ...*device) {
	t.Helper()
	for range 1000 {
		moved := false
		for _, d := range ds {
			d.e.NotifyRemote(s.seq())
			p, err := d.e.Step(t.Context())
			if err != nil {
				t.Fatalf("%s: step: %v", d.e.cfg.DeviceID, err)
			}
			moved = moved || p
		}
		if !moved {
			return
		}
	}
	t.Fatal("did not settle")
}
