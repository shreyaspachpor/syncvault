package syncengine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shreyaspachpor/syncvault/pkg/names"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/scanner"
	"github.com/shreyaspachpor/syncvault/client/localdb"
	"github.com/shreyaspachpor/syncvault/pkg/apierr"
	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

var errChangedWhileReading = errors.New("the file changed while it was being uploaded")

// scan walks Root and queues every path whose size, mtime or type differs from the last synced state,
// plus synced paths that are gone (local deletes).
func (e *Engine) scan() error {
	var firstErr error
	ms, err := e.db.Mounts()
	if err != nil {
		return err
	}
	skip := func(rel string, dir bool) bool {
		return e.ign.Match(rel, dir) || slices.ContainsFunc(ms, func(m localdb.Mount) bool { return strings.HasPrefix(rel, m.Path+"/") })
	}
	found := scanner.Walk(e.fs, e.cfg.Root, skip, func(rel string, err error) {
		if firstErr == nil {
			firstErr = fmt.Errorf("scan %s: %w", rel, err)
		}
	})
	all, err := e.db.All()
	if err != nil {
		return err
	}
	synced := make(map[string]localdb.Entry, len(all))
	for _, ent := range all {
		synced[ent.Path] = ent
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	seen := make(map[string]bool, len(found))
	for _, f := range found {
		seen[f.Path] = true
		ent, ok := synced[f.Path]
		if !ok || ent.IsDir != f.IsDir || (!f.IsDir && (ent.Size != f.Size || ent.MtimeNs != f.Mtime.UnixNano())) {
			e.enqueueLocked(f.Path)
		}
	}
	for _, ent := range all {
		if !seen[ent.Path] && !e.ign.Match(ent.Path, ent.IsDir) {
			e.enqueueLocked(ent.Path)
		}
	}
	return firstErr
}

// handleLocal brings the server in line with one local path.
func (e *Engine) handleLocal(ctx context.Context, p string) error {
	st, err := e.fs.Stat(e.abs(p))
	if err != nil && !isNotExist(err) {
		return err
	}
	exists := err == nil
	isDir := exists && st.IsDir()
	if e.ign.Match(p, isDir) || e.mountUnder(p) || e.underVault(p) { // a mount's contents are its own engine's
		return nil
	}
	if p == ".syncvaultignore" {
		e.loadIgnore()
	}
	if exists && !isDir {
		if tag, ok := e.selfWrites[p]; ok {
			delete(e.selfWrites, p)
			if tag.size == st.Size() && tag.mtime == st.ModTime().UnixNano() && e.clock.Now().Sub(tag.at) < echoWindow {
				return nil // the watcher's echo of our own download
			}
		}
	}
	ent, known, err := e.db.Get(p)
	if err != nil {
		return err
	}
	if e.cfg.ReadOnly {
		return e.restore(ctx, p, st, ent, known, exists)
	}
	if !known || exists { // not (or no longer) a delete to hold
		e.mu.Lock()
		delete(e.pendingDel, p)
		e.mu.Unlock()
	}
	if known && e.isMount(ent.FileID) {
		if !exists && e.holdDelete(p) {
			return nil // maybe renamed or moved: moveMount claims it when the new folder is handled
		}
		if !exists || !isDir { // never deleted from here: the Syncer fetches the shared folder again
			e.emit(Event{Kind: MountsChanged})
		}
		return nil
	}
	if known && !exists && e.holdDelete(p) {
		return nil // maybe the first half of a move; decided when the create shows up or the window ends
	}
	if np, ok := e.moving[ent.FileID]; ok && known && !exists { // a Move of this item failed on the network
		delete(e.moving, ent.FileID)
		if _, err := e.fs.Stat(e.abs(np)); err == nil { // and its new path is still there: try the Move again first
			e.mu.Lock()
			e.pendingDel[p] = e.clock.Now().Add(MoveWindow)
			e.mu.Unlock()
			e.NotifyLocal(np)
			return nil
		}
	}
	if known && (!exists || ent.IsDir != isDir) { // deleted, or replaced by the other type
		if _, err := e.fs.Stat(e.cfg.Root); err != nil { // an unplugged drive is not a delete of everything
			return errRootGone
		}
		if err := e.api.Delete(ctx, ent.FileID); err != nil && connect.CodeOf(err) != connect.CodeNotFound {
			return err
		}
		if err := e.db.DeleteTree(p); err != nil {
			return err
		}
		_ = e.db.DeleteUpload(p)
		e.noteRecent(p, "delete")
		known = false
	}
	switch {
	case !exists:
		return nil
	case isDir:
		if known {
			return nil
		}
		if moved, err := e.moveMount(ctx, p); moved || err != nil {
			return err
		}
		if e.hasVaultMarker(p) { // a vault's folder that is not (or no longer) a mount: plaintext stays local
			e.log.Debug("not uploaded: an encrypted vault's folder", "path", p)
			return nil
		}
		if moved, err := e.moveFolder(ctx, p); moved || err != nil {
			return err
		}
		if _, err := e.ensureFolder(ctx, p); err != nil {
			return err
		}
		// A folder that appeared with contents (moved or copied in) gets no event per child.
		des, err := e.fs.ReadDir(e.abs(p))
		if err != nil {
			return err
		}
		e.mu.Lock()
		for _, de := range des {
			e.enqueueLocked(join(p, de.Name()))
		}
		e.mu.Unlock()
		return nil
	case known && ent.Size == st.Size() && ent.MtimeNs == st.ModTime().UnixNano():
		return nil
	}
	return e.upload(ctx, p, st, ent, known)
}

// chunkInfo describes one chunk of a local file; the bytes are re-read when needed, never kept.
type chunkInfo struct {
	hash   hashing.Hash
	off    int64
	n      int
	enc    string
	epoch  uint32 // the vault key epoch it was encrypted under; 0 outside a vault
	stored int64
	sum    string // base64 SHA-256 of the stored bytes
}

// hashFile chunks a file the way every client does: FastCDC, zstd when it saves 5%, SHA-256 of what is stored.
func (e *Engine) hashFile(name string) ([]chunkInfo, hashing.Hash, error) {
	var epoch uint32
	if v := e.cfg.Vault; v != nil {
		epoch = v.snapshot().Epoch // one key for the whole file, even if a rotation lands meanwhile
	}
	return e.hashFileAt(name, epoch)
}

func isStale(err error) bool {
	return apierr.Reason(err) == v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH
}

// epochOf is the vault key epoch a file's chunks were encrypted under; 0 outside a vault.
func (e *Engine) epochOf(chunks []chunkInfo) uint32 {
	if len(chunks) > 0 {
		return chunks[0].epoch
	}
	if v := e.cfg.Vault; v != nil {
		return v.snapshot().Epoch
	}
	return 0
}

// vaultMoved is true when err says the vault key was rotated and, after fetching the keys again, the current
// epoch is no longer used: the caller then redoes its work with the new key. Without new keys it is false, so
// the error surfaces instead of looping.
func (e *Engine) vaultMoved(ctx context.Context, err error, used uint32) bool {
	v := e.cfg.Vault
	if v == nil {
		return false
	}
	switch apierr.Reason(err) {
	case v1.ErrorReason_ERROR_REASON_ROTATION_REQUIRED:
		// A member left: rotate (a no-op if someone else just did), then redo the upload under the new key. A
		// locked or read-only client cannot, and the error surfaces so the upload is retried later.
		if v.Rotate == nil || e.cfg.ReadOnly || v.Rotate(ctx) != nil {
			return false
		}
		_, rerr := v.refresh(ctx)
		return rerr == nil
	case v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH:
	default:
		return false
	}
	if _, rerr := v.refresh(ctx); rerr != nil {
		return false
	}
	return v.snapshot().Epoch != used
}

// sameContent reports whether the file at name has the content hash want under any epoch's key.
func (e *Engine) sameContent(name, want string) (hashing.Hash, bool, error) {
	var epochs []uint32
	if v := e.cfg.Vault; v != nil {
		for ep := range v.snapshot().Keys {
			epochs = append(epochs, ep)
		}
	} else {
		epochs = []uint32{0}
	}
	var h hashing.Hash
	for _, ep := range epochs {
		_, h, err := e.hashFileAt(name, ep)
		if err != nil || h.String() == want {
			return h, err == nil, err
		}
	}
	return h, false, nil
}

func (e *Engine) hashFileAt(name string, epoch uint32) ([]chunkInfo, hashing.Hash, error) {
	f, err := e.fs.Open(name)
	if err != nil {
		return nil, hashing.Hash{}, err
	}
	defer f.Close()
	var out []chunkInfo
	var cs []chunker.Chunk
	c := chunker.New(f)
	for {
		ch, data, err := c.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, hashing.Hash{}, err
		}
		ch.Hash = e.idAt(data, epoch)
		body, enc := e.encode(data, epoch)
		sum := sha256.Sum256(body)
		out = append(out, chunkInfo{hash: ch.Hash, off: ch.Offset, n: ch.Length, enc: enc, epoch: epoch, stored: int64(len(body)),
			sum: base64.StdEncoding.EncodeToString(sum[:])})
		cs = append(cs, ch)
	}
	return out, chunker.ContentHash(cs), nil
}

func (e *Engine) upload(ctx context.Context, p string, st fs.FileInfo, ent localdb.Entry, known bool) error {
	size, mtime := st.Size(), st.ModTime().UnixNano()
	chunks, hash, err := e.hashFile(e.abs(p))
	if err != nil {
		return err
	}
	if known && ent.Hash == hash.String() { // touched, not changed
		ent.Size, ent.MtimeNs = size, mtime
		return e.db.Put(ent)
	}
	if !known {
		if moved, err := e.moveFile(ctx, p, st, hash.String()); moved || err != nil {
			return err
		}
	}

	var sid string
	var missing []*v1.ChunkUpload
	resumed := false
	replay := false // committed before, reply lost: changes since then may already have passed our cursor
	if u, ok, _ := e.db.GetUpload(p); ok && u.Size == size && u.MtimeNs == mtime {
		if s, err := e.api.GetUploadSession(ctx, u.SessionID); err == nil && (s.GetStatus() == "open" || s.GetStatus() == "committed") {
			sid, missing, replay = u.SessionID, s.GetMissing(), s.GetStatus() == "committed"
			resumed = true
			e.log.Debug("resuming upload", "path", p, "missing", len(missing))
		}
	}
	if sid == "" {
		parentID, err := e.ensureFolder(ctx, parent(p))
		if err != nil {
			return err
		}
		req := &v1.StartUploadRequest{ParentId: parentID, Name: path.Base(p), Size: size, KeyEpoch: e.epochOf(chunks)}
		if known {
			req.FileId, req.BaseVersion = ent.FileID, ent.Version
		}
		for _, c := range chunks {
			req.Chunks = append(req.Chunks, &v1.ChunkRef{Hash: c.hash.String(), Size: int64(c.n), Encoding: c.enc,
				StoredSize: c.stored, ChecksumSha256: c.sum})
		}
		res, err := e.api.StartUpload(ctx, req)
		if e.vaultMoved(ctx, err, req.GetKeyEpoch()) { // rotated since we chunked: chunk again under the new key
			return e.upload(ctx, p, st, ent, known)
		}
		if err != nil {
			return err
		}
		sid, missing = res.GetSessionId(), res.GetMissing()
		if err := e.db.PutUpload(localdb.Upload{Path: p, SessionID: sid, Size: size, MtimeNs: mtime}); err != nil {
			return err
		}
	}
	if err := e.putChunks(ctx, e.abs(p), chunks, missing); err != nil {
		return err
	}
	res, err := e.api.CommitUpload(ctx, sid)
	// Rotated while this session was open. A resumed session may predate a rotation we already know about, so
	// redo it either way; the saved session is gone by then, so this cannot loop.
	if moved := e.vaultMoved(ctx, err, e.epochOf(chunks)); moved || (resumed && isStale(err)) {
		_ = e.db.DeleteUpload(p)
		return e.upload(ctx, p, st, ent, known)
	}
	if connect.CodeOf(err) == connect.CodeFailedPrecondition && known {
		// Deleted on the server meanwhile: the local edit survives as a new file (CP7 restores the old one instead).
		_ = e.db.DeleteUpload(p)
		if err := e.db.DeleteTree(p); err != nil {
			return err
		}
		return e.upload(ctx, p, st, localdb.Entry{}, false)
	}
	if err != nil {
		return err
	}
	_ = e.db.DeleteUpload(p)
	f := res.GetFile()
	stored := localdb.Entry{Path: p, Namespace: f.GetNamespaceId(), FileID: f.GetId(), Version: res.GetVersionNo(),
		Size: size, MtimeNs: mtime, Hash: hash.String(), Chunks: dbChunks(chunks)}
	if other, ok, err := e.db.ByFileID(f.GetId()); err != nil {
		return err
	} else if ok && other.Path != p { // replay: the file has since been moved and synced at its new path
		if err := e.fs.Remove(e.abs(p)); err != nil && !isNotExist(err) {
			return err
		}
		e.noteRecent(other.Path, "move")
		return nil
	}
	if !res.GetConflictedCopy() {
		e.noteRecent(p, "upload")
		if err := e.db.Put(stored); err != nil {
			return err
		}
		if replay || !e.placedAt(f, p) { // moved on the server meanwhile, by a change we may already have passed
			return e.recheck(ctx, f.GetId())
		}
		return nil
	}
	// The server kept someone else's newer version and stored ours as a conflicted copy next to it.
	cp := join(parent(p), f.GetName())
	if _, err := e.fs.Stat(e.abs(cp)); err == nil { // an older copy the server has not seen has this name: never overwrite it
		if err := e.moveAside(cp); !errors.Is(err, errMovedAside) {
			return err
		}
	}
	if err := e.fs.Rename(e.abs(p), e.abs(cp)); err != nil {
		return err
	}
	stored.Path = cp
	if cst, err := e.fs.Stat(e.abs(cp)); err == nil {
		stored.MtimeNs = cst.ModTime().UnixNano()
	}
	if err := e.db.Put(stored); err != nil {
		return err
	}
	e.noteRecent(cp, "conflict")
	e.emit(Event{Kind: ConflictCreated, Path: cp})
	if replay {
		if err := e.recheck(ctx, f.GetId()); err != nil {
			return err
		}
	}
	if !known {
		return nil // the file that took the name arrives through the change log
	}
	info, err := e.api.Stat(ctx, ent.FileID)
	if err != nil {
		return err
	}
	return e.applyRemote(ctx, info.GetId(), info, false)
}

func dbChunks(cs []chunkInfo) []localdb.Chunk {
	out := make([]localdb.Chunk, len(cs))
	for i, c := range cs {
		out[i] = localdb.Chunk{Hash: c.hash.String(), Offset: c.off, Length: int64(c.n)}
	}
	return out
}

// putChunks uploads the chunks the server is missing, transferPar at a time, re-reading each from disk.
func (e *Engine) putChunks(ctx context.Context, name string, chunks []chunkInfo, missing []*v1.ChunkUpload) error {
	if len(missing) == 0 {
		return nil
	}
	byHash := make(map[string]chunkInfo, len(chunks))
	for _, c := range chunks {
		byHash[c.hash.String()] = c
	}
	f, err := e.fs.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return parallel(len(missing), func(i int) error {
		m := missing[i]
		c, ok := byHash[m.GetHash()]
		if !ok {
			return fmt.Errorf("server asked for unknown chunk %s", m.GetHash())
		}
		buf := make([]byte, c.n)
		if _, err := f.ReadAt(buf, c.off); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if e.idAt(buf, c.epoch) != c.hash {
			return errChangedWhileReading
		}
		body, _ := e.encode(buf, c.epoch) // deterministic: the same bytes and encoding as in StartUpload
		return e.retry(ctx, func() error { return e.api.PutBlob(ctx, m.GetUrl(), m.GetHeaders(), body) })
	})
}

// ensureFolder returns the server id of folder p ("" for the root), creating it (and its parents) if needed.
func (e *Engine) ensureFolder(ctx context.Context, p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if ent, ok, err := e.db.Get(p); err != nil || (ok && ent.IsDir) {
		return ent.FileID, err
	}
	parentID, err := e.ensureFolder(ctx, parent(p))
	if err != nil {
		return "", err
	}
	name := path.Base(p)
	f, err := e.api.CreateFolder(ctx, parentID, name)
	if connect.CodeOf(err) == connect.CodeAlreadyExists { // created elsewhere too: adopt it
		entries, lerr := e.api.ListFolder(ctx, parentID)
		if lerr != nil {
			return "", lerr
		}
		for _, x := range entries {
			if x.GetName() == name && x.GetIsDir() {
				f, err = x, nil
			}
		}
		if err != nil { // the name is taken by a file, or by a folder differing only in case
			return "", e.moveAside(p)
		}
		if known, ok, kerr := e.db.ByFileID(f.GetId()); kerr != nil {
			return "", kerr
		} else if ok && known.Path != p { // our synced folder, renamed on the server: apply that rename first
			if err := e.applyRemote(ctx, f.GetId(), f, false); err != nil {
				return "", err
			}
			return "", errMovedAside // p's contents were moved aside or merged; the queue looks again
		}
	}
	if err != nil {
		return "", err
	}
	if err := e.fs.MkdirAll(e.abs(p)); err != nil {
		return "", err
	}
	if err := e.db.Put(localdb.Entry{Path: p, Namespace: f.GetNamespaceId(), FileID: f.GetId(), IsDir: true}); err != nil {
		return "", err
	}
	e.noteRecent(p, "folder")
	return f.GetId(), nil
}

// parallel runs fn(0..n-1), transferPar at a time, and returns the first error (stopping new work after it).
func parallel(n int, fn func(i int) error) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	sem := make(chan struct{}, transferPar)
	for i := range n {
		mu.Lock()
		stop := first != nil
		mu.Unlock()
		if stop {
			break
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := fn(i); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return first
}

// retry calls fn up to 4 times with exponential backoff (200 ms, 400 ms, 800 ms).
func (e *Engine) retry(ctx context.Context, fn func() error) error {
	delay := 200 * time.Millisecond
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil || attempt == 4 || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.clock.After(delay):
		}
		delay *= 2
	}
}

// holdDelete reports whether the local delete of p should wait: for MoveWindow after it is first seen, in
// case p was renamed or moved and its new path has not been handled yet.
func (e *Engine) holdDelete(p string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.pendingDel[p]
	if !ok {
		e.pendingDel[p] = e.clock.Now().Add(MoveWindow)
		return true
	}
	if e.clock.Now().Before(t) {
		return true
	}
	delete(e.pendingDel, p)
	return false
}

// holding reports whether p's local delete is held back as a possible move (see holdDelete).
func (e *Engine) holding(p string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.pendingDel[p]
	return ok && e.clock.Now().Before(t)
}

// missing lists synced entries whose path is gone from disk (the old halves of possible moves), by path.
// shortcut: reads the whole state table per new path; index by hash if large trees make it slow.
func (e *Engine) missing(dir bool, hash string) ([]localdb.Entry, error) {
	all, err := e.db.All()
	if err != nil {
		return nil, err
	}
	var out []localdb.Entry
	for _, x := range all {
		if x.IsDir != dir || (!dir && x.Hash != hash) {
			continue
		}
		if _, err := e.fs.Stat(e.abs(x.Path)); isNotExist(err) {
			out = append(out, x)
		}
	}
	return out, nil
}

// moveTo sends Move for the synced entry from, now at p on disk, and updates the state to match.
func (e *Engine) moveTo(ctx context.Context, from localdb.Entry, p string) (bool, error) {
	parentID, err := e.ensureFolder(ctx, parent(p))
	if err != nil {
		return false, err
	}
	if _, err := e.api.Move(ctx, from.FileID, parentID, path.Base(p)); err != nil {
		if isMoveCycle(err) {
			return false, e.undoMove(from, p)
		}
		switch connect.CodeOf(err) {
		case connect.CodeNotFound, connect.CodeAlreadyExists, connect.CodeInvalidArgument:
			return false, nil // gone or blocked on the server: sync the new path as new, the old as deleted
		}
		e.moving[from.FileID] = p // retried before the old path is deleted, or the folder would be deleted and re-created
		return false, err
	}
	delete(e.moving, from.FileID)
	if err := e.db.MoveTree(from.Path, p); err != nil {
		return false, err
	}
	e.mu.Lock()
	delete(e.pendingDel, from.Path)
	e.mu.Unlock()
	e.noteRecent(p, "move")
	return true, nil
}

// moveFile turns a new file with the content of a synced file missing from disk into a Move.
func (e *Engine) moveFile(ctx context.Context, p string, st fs.FileInfo, hash string) (bool, error) {
	cands, err := e.missing(false, hash)
	if err != nil || len(cands) == 0 {
		return false, err
	}
	from := cands[0]
	if ok, err := e.moveTo(ctx, from, p); !ok || err != nil {
		return false, err
	}
	from.Path, from.Size, from.MtimeNs = p, st.Size(), st.ModTime().UnixNano()
	return true, e.db.Put(from)
}

// moveFolder turns a new folder holding every child of a synced folder missing from disk into a Move. Everything
// under it is then queued, so edits and deletes made along with the move still sync.
func (e *Engine) moveFolder(ctx context.Context, p string) (bool, error) {
	c, ok, err := e.moveSource(p)
	if !ok || err != nil {
		return false, err
	}
	if ok, err := e.moveTo(ctx, c, p); !ok || err != nil {
		return false, err
	}
	e.enqueueTree(p)
	return true, nil
}

// moveSource finds the synced folder, missing from disk, that the new folder p holds every child of.
func (e *Engine) moveSource(p string) (localdb.Entry, bool, error) {
	cands, err := e.missing(true, "")
	if err != nil {
		return localdb.Entry{}, false, err
	}
	for _, c := range cands {
		kids, err := e.db.Children(c.Path)
		if err != nil {
			return localdb.Entry{}, false, err
		}
		if len(kids) == 0 && path.Base(c.Path) != path.Base(p) {
			continue // an empty folder matches only by name
		}
		all := true
		for _, k := range kids {
			if _, err := e.fs.Stat(e.abs(join(p, path.Base(k.Path)))); err != nil {
				all = false
				break
			}
		}
		if all {
			return c, true, nil
		}
	}
	return localdb.Entry{}, false, nil
}

// errMovedAside ends handling of a path that was renamed locally; the new path is queued instead.
var errMovedAside = errors.New("renamed to a conflicted copy")

// moveAside renames the unsynced local file or folder p, whose name the server already has for something else
// (as on a case-sensitive disk holding both "B" and "b"), to a conflicted-copy name and queues it.
func (e *Engine) moveAside(p string) error {
	now := e.clock.Now()
	for n := 1; n <= 20; n++ {
		cp := join(parent(p), names.Conflict(path.Base(p), e.cfg.DeviceName, now, n))
		if _, err := e.fs.Stat(e.abs(cp)); !isNotExist(err) {
			continue
		}
		if err := e.fs.Rename(e.abs(p), e.abs(cp)); err != nil {
			return err
		}
		e.noteRecent(cp, "conflict")
		e.emit(Event{Kind: ConflictCreated, Path: cp})
		e.NotifyLocal(cp)
		return errMovedAside
	}
	return fmt.Errorf("no free conflicted-copy name for %s", p)
}

// recheck applies file id's current server state, for when the change log may have passed it by.
func (e *Engine) recheck(ctx context.Context, id string) error {
	info, err := e.api.Stat(ctx, id)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return e.applyRemote(ctx, id, nil, true)
	}
	if err != nil {
		return err
	}
	return e.applyRemote(ctx, id, info, false)
}

// placedAt reports whether the server's name and folder for f match local path p.
func (e *Engine) placedAt(f *v1.FileInfo, p string) bool {
	if f.GetName() != path.Base(p) {
		return false
	}
	if parent(p) == "" {
		return f.GetParentId() == ""
	}
	ent, ok, err := e.db.Get(parent(p))
	return err == nil && ok && ent.FileID == f.GetParentId()
}

// errMoveUndone ends handling of a path whose folder move the server dropped and the engine put back.
var errMoveUndone = errors.New("folder move undone")

// isMoveCycle reports whether the server dropped a Move because it would put a folder inside itself (ADR 0013).
func isMoveCycle(err error) bool {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return false
	}
	for _, d := range ce.Details() {
		if v, err := d.Value(); err == nil {
			if ed, ok := v.(*v1.ErrorDetail); ok && ed.GetReason() == v1.ErrorReason_ERROR_REASON_MOVE_CYCLE {
				return true
			}
		}
	}
	return false
}

// undoMove puts the folder that the user moved to p back at the synced path from.Path, as the server's total
// order dropped the move (another device's move came first and would have made a cycle). Edits inside travel
// with the folder and are queued again; the pull then applies wherever the server says the folder is. The
// folder is never re-created, so no file is lost or uploaded twice.
func (e *Engine) undoMove(from localdb.Entry, p string) error {
	if _, err := e.fs.Stat(e.abs(parent(from.Path))); parent(from.Path) != "" && err != nil {
		return fmt.Errorf("cannot undo the move of %s: its old folder is missing: %w", from.Path, err)
	}
	if err := e.fs.Rename(e.abs(p), e.abs(from.Path)); err != nil {
		return err
	}
	e.log.Debug("move dropped: it would make a cycle", "from", from.Path, "to", p)
	e.mu.Lock()
	delete(e.pendingDel, from.Path)
	e.remoteDirty = true // the move that won is in the change log; the next pull applies it
	e.mu.Unlock()
	e.noteRecent(from.Path, "move")
	e.NotifyLocal(from.Path)
	e.enqueueTree(from.Path)
	return errMoveUndone
}
