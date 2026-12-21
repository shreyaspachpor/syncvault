// Package memserver is an in-memory model of the SyncVault server with the semantics the sync engine relies
// on: versions that only go up, conflicted copies on stale commits and taken names, edits that revive deleted
// files and folders, moves (last one wins), chunk dedup with reference counts, a change log carrying current
// state, and Merkle tree hashes. Engine tests and the simulator (sim/) run against it; the real server's
// behaviour is pinned by its own integration tests in server/cmd/server.
package memserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/pkg/apierr"
	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/pkg/merkle"
	"github.com/shreyaspachpor/syncvault/pkg/names"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// Namespace is the one namespace the model serves.
const Namespace = "ns"

// SetVault makes the model's namespace an end-to-end encrypted vault, as the real server's uploads service
// treats one: chunks must be raw at plaintext size + crypto.Overhead. The key is only for checking: the model
// reports (Violations) any stored chunk that is not valid ciphertext of a chunk whose ID is its keyed hash,
// which the real server cannot see but the tests and the simulator can.
func (s *Server) SetVault(key crypto.Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vault = []crypto.Key{key}
}

// RotateVault starts the next key epoch with key (ADR 0012): uploads under an older epoch are refused, and
// chunks under any epoch's key are valid.
func (s *Server) RotateVault(key crypto.Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vault = append(s.vault, key)
	s.rotationRequired = false
}

// MemberLeft models a member leaving the vault: held are the keys they had. Uploads are refused until the key is
// rotated, and the model reports (Violations) any chunk committed afterwards that one of those keys opens.
func (s *Server) MemberLeft(held []crypto.Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rotationRequired = true
	s.leaked = append(s.leaked, held...)
}

// RotationRequired reports whether a member left and nobody has rotated since.
func (s *Server) RotationRequired() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rotationRequired
}

// Epoch is the vault's current key epoch (0 when the namespace is not a vault).
func (s *Server) Epoch() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return uint32(len(s.vault)) //nolint:gosec // a handful
}

// Violations lists the vault rules broken by what clients stored; empty for a correct client.
func (s *Server) Violations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.violations)
}

// BlobsContaining returns the hashes of stored chunks that contain needle.
func (s *Server) BlobsContaining(needle []byte) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for h, b := range s.blobs {
		if strings.Contains(string(b), string(needle)) {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}

// Server is the shared state; API gives one device a connection to it.
type Server struct {
	mu       sync.Mutex
	now      func() time.Time
	files    map[string]*file
	blobs    map[string][]byte
	encs     map[string]string
	refs     map[string]int // chunk hash -> references from versions, kept like the real ref_count
	sessions map[string]*session
	log      []*v1.Change
	ids      int
	Puts     int // chunk PUTs, for delta checks
	Cycles   int // Moves dropped for MOVE_CYCLE

	vault            []crypto.Key // set: the namespace is an encrypted vault (one key per epoch) and the model enforces the server's vault rules
	rotationRequired bool         // a member left and nobody has rotated yet
	leaked           []crypto.Key // keys held by members who left
	violations       []string     // what a vault client got wrong, for the simulator to report
}

type file struct {
	info     *v1.FileInfo
	deleted  bool
	versions [][]*v1.ChunkRef // versions[n-1] is version n
}

type session struct {
	req    *v1.StartUploadRequest
	device string
	result *v1.CommitUploadResponse
}

// New returns an empty server; now stamps conflicted-copy names.
func New(now func() time.Time) *Server {
	return &Server{now: now, files: map[string]*file{}, blobs: map[string][]byte{}, encs: map[string]string{},
		refs: map[string]int{}, sessions: map[string]*session{}}
}

// API connects a device, named for its conflicted copies.
func (s *Server) API(device string) *API { return &API{s: s, device: device} }

// Seq is the newest change-log sequence number.
func (s *Server) Seq() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.log))
}

func (s *Server) id(prefix string) string {
	s.ids++
	return fmt.Sprintf("%s%04d", prefix, s.ids)
}

func (s *Server) record(f *file, action string, version int64, device string) {
	s.log = append(s.log, &v1.Change{Seq: int64(len(s.log) + 1), FileId: f.info.GetId(), Action: action, VersionNo: version, ActorDeviceId: device})
}

// child finds a live item by name, case-insensitively like the real server.
func (s *Server) child(parentID, name string) *file {
	for _, f := range s.files {
		if !f.deleted && f.info.GetParentId() == parentID && strings.EqualFold(f.info.GetName(), name) {
			return f
		}
	}
	return nil
}

func (s *Server) children(parentID string) []*file {
	var out []*file
	for _, f := range s.files {
		if !f.deleted && f.info.GetParentId() == parentID {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b *file) int { return strings.Compare(a.info.GetName(), b.info.GetName()) })
	return out
}

func (s *Server) add(parentID, name string, dir bool) *file {
	prefix := "f"
	if dir {
		prefix = "d"
	}
	f := &file{info: &v1.FileInfo{Id: s.id(prefix), NamespaceId: Namespace, ParentId: parentID, Name: name, IsDir: dir}}
	s.files[f.info.Id] = f
	return f
}

// revive brings f and the deleted folders above it back, renaming any that a live sibling now holds.
func (s *Server) revive(f *file, device string) {
	for f != nil && f.deleted {
		if s.child(f.info.GetParentId(), f.info.GetName()) != nil {
			at := s.now()
			for n := 1; ; n++ {
				if name := names.Restored(f.info.GetName(), at, n); s.child(f.info.GetParentId(), name) == nil {
					f.info.Name = name
					break
				}
			}
		}
		f.deleted = false
		s.record(f, "restore", 0, device)
		f = s.files[f.info.GetParentId()]
	}
}

func notFound() error { return connect.NewError(connect.CodeNotFound, errors.New("not found")) }

// moveCycle mirrors the real server: FAILED_PRECONDITION with reason MOVE_CYCLE (ADR 0013).
func moveCycle() error {
	e := connect.NewError(connect.CodeFailedPrecondition, errors.New("a folder cannot be moved into itself"))
	if d, err := connect.NewErrorDetail(&v1.ErrorDetail{Reason: v1.ErrorReason_ERROR_REASON_MOVE_CYCLE}); err == nil {
		e.AddDetail(d)
	}
	return e
}

func nameTaken() error {
	return connect.NewError(connect.CodeAlreadyExists, errors.New("a file or folder with this name already exists here"))
}

// API is one device's connection; it implements syncengine.API.
type API struct {
	s      *Server
	device string
}

// ListFolder lists a folder's live children.
func (a *API) ListFolder(_ context.Context, folderID string) ([]*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	var out []*v1.FileInfo
	for _, f := range a.s.children(folderID) {
		out = append(out, f.info)
	}
	return out, nil
}

// Stat returns a live item.
func (a *API) Stat(_ context.Context, id string) (*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted {
		return nil, notFound()
	}
	return f.info, nil
}

// CreateFolder makes a folder in a live parent.
func (a *API) CreateFolder(_ context.Context, parentID, name string) (*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if p, ok := a.s.files[parentID]; parentID != "" && (!ok || p.deleted) {
		return nil, notFound()
	}
	if a.s.child(parentID, name) != nil {
		return nil, nameTaken()
	}
	f := a.s.add(parentID, name, true)
	a.s.record(f, "create", 0, a.device)
	return f.info, nil
}

// Delete moves an item and everything under it to the trash.
func (a *API) Delete(_ context.Context, id string) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted {
		return notFound()
	}
	var del func(f *file)
	del = func(f *file) {
		for _, c := range a.s.children(f.info.GetId()) {
			del(c)
		}
		f.deleted = true
		a.s.record(f, "delete", 0, a.device)
	}
	del(f)
	return nil
}

// Move renames or moves a live item. Moves apply in arrival order (the server is the total order); one that would
// put a folder inside its own subtree is dropped with MOVE_CYCLE.
func (a *API) Move(_ context.Context, id, newParentID, newName string) (*v1.FileInfo, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted {
		return nil, notFound()
	}
	for p := newParentID; p != ""; p = a.s.files[p].info.GetParentId() {
		pf, ok := a.s.files[p]
		if !ok || pf.deleted {
			return nil, notFound()
		}
		if p == id {
			a.s.Cycles++
			return nil, moveCycle()
		}
	}
	if c := a.s.child(newParentID, newName); c != nil && c != f {
		return nil, nameTaken()
	}
	f.info.ParentId, f.info.Name = newParentID, newName
	a.s.record(f, "move", f.info.GetCurrentVersion(), a.device)
	return f.info, nil
}

// GetDownloadPlan lists the current version's chunks.
func (a *API) GetDownloadPlan(_ context.Context, id string) (*v1.GetDownloadPlanResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	f, ok := a.s.files[id]
	if !ok || f.deleted || f.info.GetIsDir() {
		return nil, notFound()
	}
	return plan(f, f.info.GetCurrentVersion()), nil
}

func plan(f *file, version int64) *v1.GetDownloadPlanResponse {
	out := &v1.GetDownloadPlanResponse{File: f.info, VersionNo: version}
	var off int64
	for _, c := range f.versions[version-1] {
		out.Chunks = append(out.Chunks, &v1.ChunkDownload{Hash: c.GetHash(), Offset: off, Length: c.GetSize(),
			Encoding: c.GetEncoding(), Url: "blob://" + c.GetHash()})
		off += c.GetSize()
	}
	return out
}

// StartUpload opens a session. A deleted target file or folder is accepted: the commit revives it.
func (a *API) StartUpload(_ context.Context, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if _, ok := a.s.files[m.GetFileId()]; m.GetFileId() != "" && !ok {
		return nil, notFound()
	}
	if _, ok := a.s.files[m.GetParentId()]; m.GetFileId() == "" && m.GetParentId() != "" && !ok {
		return nil, notFound()
	}
	if a.s.vault != nil {
		if a.s.rotationRequired {
			return nil, apierr.New(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_ROTATION_REQUIRED, "a member left")
		}
		if m.GetKeyEpoch() != uint32(len(a.s.vault)) { //nolint:gosec // a handful
			return nil, apierr.New(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH, "the vault key was rotated")
		}
		for _, c := range m.GetChunks() {
			if c.GetEncoding() != "raw" || c.GetStoredSize() != c.GetSize()+crypto.Overhead {
				return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("vault chunks must be raw ciphertext"))
			}
		}
	}
	sid := a.s.id("s")
	a.s.sessions[sid] = &session{req: m, device: a.device}
	return &v1.StartUploadResponse{SessionId: sid, Missing: a.s.missing(m.GetChunks())}, nil
}

func (s *Server) missing(refs []*v1.ChunkRef) []*v1.ChunkUpload {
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

// GetUploadSession reports what a session still misses.
func (a *API) GetUploadSession(_ context.Context, id string) (*v1.GetUploadSessionResponse, error) {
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

// CommitUpload writes the version (idempotent per session) following the conflict rules.
func (a *API) CommitUpload(_ context.Context, id string) (*v1.CommitUploadResponse, error) {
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
	if a.s.vault != nil && a.s.rotationRequired {
		return nil, apierr.New(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_ROTATION_REQUIRED, "a member left")
	}
	if a.s.vault != nil && m.GetKeyEpoch() != uint32(len(a.s.vault)) { //nolint:gosec // a handful
		return nil, apierr.New(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH, "the vault key was rotated")
	}
	if len(a.s.missing(m.GetChunks())) > 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("chunks missing"))
	}
	for _, c := range m.GetChunks() { // nothing committed from now on may open under a key a departed member holds
		for _, k := range a.s.leaked {
			if _, err := crypto.DecryptChunk(k, a.s.blobs[c.GetHash()], []byte(Namespace)); err == nil {
				a.s.violations = append(a.s.violations, "chunk "+c.GetHash()+" committed after a member left opens under their key")
			}
		}
	}
	conflictCopy := func(parentID, name string) *file {
		for n := 1; ; n++ {
			if cn := names.Conflict(name, sess.device, a.s.now(), n); a.s.child(parentID, cn) == nil {
				return a.s.add(parentID, cn, false)
			}
		}
	}
	var target *file
	conflict := false
	if m.GetFileId() != "" {
		f := a.s.files[m.GetFileId()]
		a.s.revive(f, a.device) // an edit wins over a delete
		if f.info.GetCurrentVersion() == m.GetBaseVersion() {
			target = f
		} else {
			target, conflict = conflictCopy(f.info.GetParentId(), f.info.GetName()), true
		}
	} else {
		a.s.revive(a.s.files[m.GetParentId()], a.device) // recreate the folder around a new file
		if a.s.child(m.GetParentId(), m.GetName()) == nil {
			target = a.s.add(m.GetParentId(), m.GetName(), false)
		} else {
			target, conflict = conflictCopy(m.GetParentId(), m.GetName()), true
		}
	}
	var hs []chunker.Chunk
	for _, c := range m.GetChunks() {
		h, _ := hashing.Parse(c.GetHash())
		hs = append(hs, chunker.Chunk{Hash: h})
		a.s.refs[c.GetHash()]++
	}
	target.versions = append(target.versions, m.GetChunks())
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

// ListChanges returns every change after since, each with the file's current state.
func (a *API) ListChanges(_ context.Context, since int64) (*v1.ListChangesResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	out := &v1.ListChangesResponse{LastSeq: since}
	for _, c := range a.s.log[min(since, int64(len(a.s.log))):] {
		f := a.s.files[c.GetFileId()]
		out.Changes = append(out.Changes, &v1.Change{Seq: c.GetSeq(), NamespaceId: Namespace, FileId: c.GetFileId(), Action: c.GetAction(),
			VersionNo: c.GetVersionNo(), File: f.info, Deleted: f.deleted})
		out.LastSeq = c.GetSeq()
	}
	return out, nil
}

// WatchChanges never sends: tests and the simulator tell engines about new changes themselves.
func (a *API) WatchChanges(ctx context.Context, _ func(*v1.WatchChangesResponse)) error {
	<-ctx.Done()
	return ctx.Err()
}

// GetTreeHash returns a folder's Merkle hash and its children's.
func (a *API) GetTreeHash(_ context.Context, folderID string) (*v1.GetTreeHashResponse, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	te, me := a.s.tree(folderID)
	return &v1.GetTreeHashResponse{Hash: merkle.FolderHash(me).String(), Children: te}, nil
}

func (s *Server) tree(id string) ([]*v1.TreeEntry, []merkle.Entry) {
	var te []*v1.TreeEntry
	var me []merkle.Entry
	for _, c := range s.children(id) {
		var h hashing.Hash
		if c.info.GetIsDir() {
			_, sub := s.tree(c.info.GetId())
			h = merkle.FolderHash(sub)
		} else {
			h, _ = hashing.Parse(c.info.GetContentHash())
		}
		te = append(te, &v1.TreeEntry{Id: c.info.GetId(), Name: c.info.GetName(), IsDir: c.info.GetIsDir(), Hash: h.String()})
		me = append(me, merkle.Entry{Name: c.info.GetName(), IsDir: c.info.GetIsDir(), Hash: h})
	}
	return te, me
}

// PutBlob stores a chunk.
func (a *API) PutBlob(_ context.Context, url string, headers map[string]string, body []byte) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	h := strings.TrimPrefix(url, "blob://")
	if a.s.vault != nil {
		ok, valid := false, false // valid ciphertext under some epoch / and named by its keyed ID under that epoch
		for _, k := range a.s.vault {
			if plain, err := crypto.DecryptChunk(k, body, []byte(Namespace)); err == nil {
				ok = true
				valid = valid || crypto.ChunkID(k, plain).String() == h
			}
		}
		switch {
		case !ok:
			a.s.violations = append(a.s.violations, "chunk "+h+" is not valid ciphertext")
		case !valid:
			a.s.violations = append(a.s.violations, "chunk "+h+" is not named by its keyed ID")
		}
	}
	a.s.blobs[h], a.s.encs[h] = slices.Clone(body), headers["enc"]
	a.s.Puts++
	return nil
}

// GetBlob fetches a chunk.
func (a *API) GetBlob(_ context.Context, url string) ([]byte, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	b, ok := a.s.blobs[strings.TrimPrefix(url, "blob://")]
	if !ok {
		return nil, notFound()
	}
	return slices.Clone(b), nil
}

// Item is a live file in Tree.
type Item struct {
	ID, Hash string
}

// Tree maps every live path to its item ("" Hash for folders).
func (s *Server) Tree() map[string]Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Item{}
	var walk func(id, prefix string)
	walk = func(id, prefix string) {
		for _, c := range s.children(id) {
			p := prefix + c.info.GetName()
			if c.info.GetIsDir() {
				out[p] = Item{ID: c.info.GetId()}
				walk(c.info.GetId(), p+"/")
			} else {
				out[p] = Item{ID: c.info.GetId(), Hash: c.info.GetContentHash()}
			}
		}
	}
	walk("", "")
	return out
}

// CheckRefs verifies that every chunk's reference count equals its uses across all versions (the GC
// invariant) and that every chunk of every version is stored, so each committed version stays readable.
func (s *Server) CheckRefs() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[string]int{}
	for _, f := range s.files {
		for n, v := range f.versions {
			for _, c := range v {
				want[c.GetHash()]++
				if _, ok := s.blobs[c.GetHash()]; !ok {
					return fmt.Errorf("%s version %d: chunk %s is not stored", f.info.GetId(), n+1, c.GetHash())
				}
			}
		}
	}
	for h, n := range s.refs {
		if want[h] != n {
			return fmt.Errorf("chunk %s: ref_count %d, used %d times", h, n, want[h])
		}
	}
	if len(want) != len(s.refs) {
		return fmt.Errorf("%d chunks used, %d counted", len(want), len(s.refs))
	}
	return nil
}

// Contents returns every version ever committed (by content hash), to check no written bytes were lost.
func (s *Server) Contents() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for _, f := range s.files {
		for _, v := range f.versions {
			var hs []chunker.Chunk
			for _, c := range v {
				h, _ := hashing.Parse(c.GetHash())
				hs = append(hs, chunker.Chunk{Hash: h})
			}
			out[chunker.ContentHash(hs).String()] = true
		}
	}
	return out
}

// CheckTree verifies the move invariant: following parent links from any live item reaches the root without a
// loop, a missing parent or a deleted one.
func (s *Server) CheckTree() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, f := range s.files {
		if f.deleted {
			continue
		}
		for p, n := f.info.GetParentId(), 0; p != ""; p, n = s.files[p].info.GetParentId(), n+1 {
			pf, ok := s.files[p]
			switch {
			case !ok || pf.deleted:
				return fmt.Errorf("%s has no live parent %s (orphan)", id, p)
			case n > len(s.files):
				return fmt.Errorf("%s is in a parent cycle", id)
			}
		}
	}
	return nil
}

// FolderIDs lists the live folders' ids, to check that moves keep a folder's identity.
func (s *Server) FolderIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for id, f := range s.files {
		if !f.deleted && f.info.GetIsDir() {
			out[id] = true
		}
	}
	return out
}
