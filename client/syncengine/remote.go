package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/shreyaspachpor/syncvault/pkg/names"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/localdb"
	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/pkg/merkle"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

const tmpDir = ".syncvault/tmp"

// syncRemote catches up with the server: a Merkle resync first when one is due, then the change log.
func (e *Engine) syncRemote(ctx context.Context, resync bool) error {
	if resync {
		if err := e.merkleResync(ctx); err != nil {
			return err
		}
		e.mu.Lock()
		e.needResync = false
		e.mu.Unlock()
	}
	return e.pullChanges(ctx)
}

// pullChanges applies the change log from the stored cursor, keeping only the final state per file.
func (e *Engine) pullChanges(ctx context.Context) error {
	cursor, err := e.db.Cursor("")
	if err != nil {
		return err
	}
	for {
		res, err := e.api.ListChanges(ctx, cursor)
		if connect.CodeOf(err) == connect.CodeOutOfRange { // CURSOR_EXPIRED: the log was compacted past us
			e.mu.Lock()
			seq := e.remoteSeq
			e.mu.Unlock()
			if seq == 0 {
				// shortcut: while polling there is no seq to restart from; we wait for the stream's first event.
				e.log.Warn("change cursor expired; waiting for the change stream to resync")
				return nil
			}
			if err := e.merkleResync(ctx); err != nil {
				return err
			}
			cursor = seq
			if err := e.db.SetCursor("", cursor); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		changes := res.GetChanges()
		if len(changes) > 0 {
			e.mu.Lock()
			e.ownNS = changes[0].GetNamespaceId()
			e.mu.Unlock()
		}
		last := make(map[string]int, len(changes))
		for i, c := range changes {
			last[c.GetFileId()] = i
		}
		for i, c := range changes {
			if last[c.GetFileId()] != i {
				continue
			}
			if f := c.GetFile(); f != nil && !c.GetDeleted() && f.GetNamespaceId() != c.GetNamespaceId() {
				if err := e.forget(c.GetFileId()); err != nil { // moved into another namespace
					return err
				}
				continue
			}
			if err := e.applyOne(ctx, c.GetFileId(), c.GetFile(), c.GetDeleted() || c.GetFile() == nil); err != nil {
				return err
			}
		}
		cursor = res.GetLastSeq()
		if err := e.db.SetCursor("", cursor); err != nil {
			return err
		}
		if !res.GetHasMore() {
			break
		}
	}
	e.mu.Lock()
	e.pulledSeq = max(e.pulledSeq, cursor)
	if e.remoteSeq > e.pulledSeq {
		e.remoteDirty = true
	}
	e.mu.Unlock()
	return nil
}

// forget drops an item that moved, with its id, into another namespace (its folder was just shared): the
// files stay on disk for that namespace's engine to adopt.
func (e *Engine) forget(id string) error {
	ent, ok, err := e.db.ByFileID(id)
	if err != nil || !ok {
		return err
	}
	e.log.Debug("moved to another namespace", "path", ent.Path)
	return e.db.DeleteTree(ent.Path)
}

// applyOne applies a remote state; a failure that retrying the batch would not fix (a bad chunk, a disk
// error on one file) is recorded and skipped, to be retried by the next Merkle resync.
func (e *Engine) applyOne(ctx context.Context, id string, f *v1.FileInfo, deleted bool) error {
	err := e.applyRemote(ctx, id, f, deleted)
	if err == nil || transient(err) {
		return err
	}
	e.addError(err)
	e.log.Warn("could not apply a remote change; skipped until the next resync", "code", connect.CodeOf(err).String())
	e.log.Debug("could not apply a remote change", "err", err)
	return nil
}

// retryable marks a local error that goes away by itself, such as a file held open by another process.
type retryable struct{ error }

func (r retryable) Unwrap() error { return r.error }

func transient(err error) bool {
	var ue *url.Error
	var he *api.HTTPError
	var re retryable
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ue) || errors.As(err, &re) {
		return true
	}
	if errors.As(err, &he) {
		return he.Status >= 500 || he.Status == 403 // 403: the presigned URL expired
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		switch ce.Code() {
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted,
			connect.CodeInternal, connect.CodeUnknown, connect.CodeUnauthenticated, connect.CodeAborted:
			return true
		}
	}
	return false
}

// applyRemote makes the local copy of file id match the server's current state f.
func (e *Engine) applyRemote(ctx context.Context, id string, f *v1.FileInfo, deleted bool) error {
	ent, known, err := e.db.ByFileID(id)
	if err != nil {
		return err
	}
	if deleted {
		if known {
			return e.removeLocal(ent)
		}
		return nil
	}
	p, err := e.remotePath(ctx, f)
	if connect.CodeOf(err) == connect.CodeNotFound {
		e.log.Debug("remote change skipped: its folder is gone", "id", id)
		return nil // its folder is gone too; that delete arrives on its own
	}
	if err != nil {
		return err
	}
	if e.ign.Match(p, f.GetIsDir()) {
		e.log.Debug("remote change skipped: ignored", "path", p)
		return nil
	}
	if !known && f.GetIsDir() { // the state may still give p to another item that has since moved or gone on the server: settle that first
		if other, ok, err := e.db.Get(p); err != nil {
			return err
		} else if ok && other.FileID != id && !e.placing[other.FileID] {
			e.placing[id], e.placing[other.FileID] = true, true
			err := e.recheck(ctx, other.FileID)
			delete(e.placing, id)
			delete(e.placing, other.FileID)
			if err != nil {
				return err
			}
		}
	}
	if known && ent.Path != p {
		if err := e.moveLocal(ctx, ent.Path, p); errors.Is(err, errPlaced) {
			return nil // placed by a re-check of the whole chain
		} else if err != nil {
			return err
		}
		ent.Path = p
	}
	if f.GetIsDir() {
		if err := e.fs.MkdirAll(e.abs(p)); err != nil {
			return err
		}
		if !known {
			e.noteRecent(p, "folder")
			if err := e.db.Put(localdb.Entry{Path: p, Namespace: f.GetNamespaceId(), FileID: f.GetId(), IsDir: true}); err != nil {
				return err
			}
		}
		if ns := f.GetMountNamespaceId(); ns != "" && e.cfg.Namespace == "" {
			return e.markMount(p, f.GetId(), ns)
		}
		return nil
	}
	if known && ent.Version >= f.GetCurrentVersion() {
		e.log.Debug("remote change skipped: up to date", "path", p, "version", ent.Version)
		return nil
	}
	return e.download(ctx, f.GetId(), p)
}

// remotePath is where f belongs locally, applying unknown parent folders first.
func (e *Engine) remotePath(ctx context.Context, f *v1.FileInfo) (string, error) {
	pid := f.GetParentId()
	if pid == "" {
		return f.GetName(), nil
	}
	for range 2 {
		par, ok, err := e.db.ByFileID(pid)
		if err != nil {
			return "", err
		}
		if ok && par.IsDir {
			return join(par.Path, f.GetName()), nil
		}
		info, err := e.api.Stat(ctx, pid)
		if err != nil {
			return "", err
		}
		if err := e.applyRemote(ctx, pid, info, false); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("cannot place %s: its folder is not synced", f.GetName())
}

// errPlaced tells applyRemote that moveLocal already placed the item by re-checking it and its folders.
var errPlaced = errors.New("placed")

func (e *Engine) moveLocal(ctx context.Context, from, to string) error {
	if strings.HasPrefix(to, from+"/") { // the server moved this folder under a folder that is still inside it here
		if mover, ok, err := e.db.Get(from); err != nil {
			return err
		} else if ok && !e.placing[mover.FileID] {
			e.placing[mover.FileID] = true
			defer delete(e.placing, mover.FileID)
			var chain []string
			for a := parent(to); a != from && a != ""; a = parent(a) {
				chain = append([]string{a}, chain...)
			}
			for _, a := range chain { // top-down: bring each ancestor to where the server has it
				if ent, ok, err := e.db.Get(a); err != nil {
					return err
				} else if ok {
					if err := e.recheck(ctx, ent.FileID); err != nil {
						return err
					}
				}
			}
			if err := e.recheck(ctx, mover.FileID); err != nil {
				return err
			}
			return errPlaced
		}
	}
	// The state may still give `to` to another item that has since been deleted or moved on the server:
	// settle that one first. placing stops a swap (A to B's path, B to A's) from recursing forever.
	if other, ok, err := e.db.Get(to); err != nil {
		return err
	} else if mover, _, _ := e.db.Get(from); ok && other.FileID != mover.FileID && !e.placing[other.FileID] {
		e.placing[mover.FileID] = true
		err := e.recheck(ctx, other.FileID)
		delete(e.placing, mover.FileID)
		if err != nil {
			return err
		}
	}
	if st, err := e.fs.Stat(e.abs(to)); err == nil && st.IsDir() { // a folder already lives at the destination
		if _, ok, err := e.db.Get(to); err != nil {
			return err
		} else if !ok { // made locally, not synced yet: keep it under a conflicted-copy name
			if err := e.moveAside(to); !errors.Is(err, errMovedAside) {
				return err
			}
		} // else a synced folder that is itself moving away: the rename fails and is retried after that
	} else if err == nil { // a file already lives at the destination
		ent, ok, err := e.db.Get(to)
		if err != nil {
			return err
		}
		if !ok || !e.unmodified(ent) { // local work the server has not seen: never overwrite it
			if err := e.keepConflictedCopy(ctx, to, false); err != nil {
				return err
			}
		} else if err := e.db.DeleteTree(to); err != nil { // a synced copy of a file moving away too
			return err
		}
	}
	if err := e.fs.MkdirAll(e.abs(parent(to))); err != nil {
		return err
	}
	if err := e.fs.Rename(e.abs(from), e.abs(to)); err != nil && !isNotExist(err) {
		return err
	}
	e.noteRecent(to, "move")
	if err := e.db.MoveTree(from, to); err != nil {
		return err
	}
	// Re-check what arrived: unsynced files carried along by a folder move now sit at new paths, and a
	// source the user already deleted (or moved) locally is now a pending local delete (or move) at to.
	e.NotifyLocal(to)
	e.enqueueTree(to)
	return nil
}

// enqueueTree queues every path under folder p, on disk and in the state database (nothing if p is a
// file), so files carried by a move and synced files missing from disk are both looked at again. Synced,
// unchanged files cost one stat each.
func (e *Engine) enqueueTree(p string) {
	var walk func(dir string)
	walk = func(dir string) {
		des, err := e.fs.ReadDir(e.abs(dir))
		if err != nil {
			return
		}
		for _, de := range des {
			c := join(dir, de.Name())
			e.NotifyLocal(c)
			if de.IsDir() {
				walk(c)
			}
		}
	}
	walk(p)
	all, err := e.db.All()
	if err != nil {
		return // the next rescan covers it
	}
	for _, x := range all {
		if strings.HasPrefix(x.Path, p+"/") {
			e.NotifyLocal(x.Path)
		}
	}
}

// unmodified reports whether the file on disk is still the synced version (a missing file counts as unmodified).
func (e *Engine) unmodified(ent localdb.Entry) bool {
	st, err := e.fs.Stat(e.abs(ent.Path))
	if err != nil {
		return isNotExist(err)
	}
	return !st.IsDir() && st.Size() == ent.Size && st.ModTime().UnixNano() == ent.MtimeNs
}

// removeLocal applies a remote delete. Files edited locally since the last sync are kept and uploaded as new.
// A mount's folder is left to the Syncer, which stops its engine before cleaning up.
func (e *Engine) removeLocal(ent localdb.Entry) error {
	if !ent.IsDir {
		if e.unmodified(ent) {
			if err := e.fs.Remove(e.abs(ent.Path)); err != nil && !isNotExist(err) {
				return err
			}
		} else {
			e.NotifyLocal(ent.Path)
		}
		e.noteRecent(ent.Path, "delete")
		return e.db.DeleteTree(ent.Path)
	}
	all, err := e.db.All()
	if err != nil {
		return err
	}
	var under []localdb.Entry
	for _, x := range all {
		if strings.HasPrefix(x.Path, ent.Path+"/") {
			under = append(under, x)
		}
	}
	slices.Reverse(under) // children before their folders
	for _, x := range append(under, ent) {
		switch {
		case e.isMount(x.FileID):
			if err := e.db.DeleteMount(x.FileID); err != nil {
				return err
			}
			e.emit(Event{Kind: MountsChanged})
		case x.IsDir:
			if err := e.fs.Remove(e.abs(x.Path)); err != nil && !isNotExist(err) {
				e.NotifyLocal(x.Path) // edited files remain inside: the folder is recreated around them
			}
		case e.unmodified(x):
			if err := e.fs.Remove(e.abs(x.Path)); err != nil && !isNotExist(err) {
				return err
			}
		default:
			e.NotifyLocal(x.Path)
		}
	}
	e.noteRecent(ent.Path, "delete")
	return e.db.DeleteTree(ent.Path)
}

// download writes the server's current version of a file to p: chunks already on disk are reused, the rest
// fetched in parallel; each chunk's BLAKE3 and the whole content hash are verified, then the temp file is
// fsynced and renamed into place. A local edit at p is first kept as a conflicted copy.
func (e *Engine) download(ctx context.Context, id, p string) error {
	plan, err := e.api.GetDownloadPlan(ctx, id)
	if err != nil {
		return err
	}
	f := plan.GetFile()
	dst := e.abs(p)
	cur, have, err := e.db.Get(p)
	if err != nil {
		return err
	}
	reuse := map[string]localdb.Chunk{}
	st, statErr := e.fs.Stat(dst)
	switch {
	case statErr != nil && !isNotExist(statErr):
		return statErr
	case statErr == nil && st.IsDir():
		return fmt.Errorf("a folder is in the way of %s", p)
	case statErr == nil && have && !cur.IsDir && st.Size() == cur.Size && st.ModTime().UnixNano() == cur.MtimeNs:
		for _, c := range cur.Chunks { // unmodified: its chunks can be reused
			reuse[c.Hash] = c
		}
	case statErr == nil:
		_, h, err := e.hashFile(dst)
		if err != nil {
			return err
		}
		if h.String() == f.GetContentHash() { // same bytes already here
			if err := e.lockFile(p); err != nil {
				return err
			}
			return e.db.Put(localdb.Entry{Path: p, Namespace: f.GetNamespaceId(), FileID: id, Version: plan.GetVersionNo(),
				Size: st.Size(), MtimeNs: st.ModTime().UnixNano(), Hash: h.String(), Chunks: planChunks(plan)})
		}
		if err := e.keepConflictedCopy(ctx, p, true); err != nil {
			return err
		}
	}

	if err := e.fs.MkdirAll(e.abs(tmpDir)); err != nil {
		return err
	}
	tmp := e.abs(tmpDir + "/" + id + ".part")
	if err := e.fetch(ctx, plan, tmp, dst, reuse); err != nil {
		_ = e.fs.Remove(tmp)
		return err
	}
	// Last look before replacing: an edit made during the download wins and is synced as a conflict next round.
	if len(reuse) > 0 {
		if now, err := e.fs.Stat(dst); err == nil && (now.Size() != cur.Size || now.ModTime().UnixNano() != cur.MtimeNs) {
			_ = e.fs.Remove(tmp)
			return fmt.Errorf("%s changed during download", p)
		}
	}
	if err := e.fs.MkdirAll(e.abs(parent(p))); err != nil {
		return err
	}
	// Windows refuses to replace a file another process has open (an indexer, an antivirus, an editor):
	// retry, and if it is still held, fail the batch so it is retried rather than skipped.
	if err := e.retry(ctx, func() error { return e.fs.Rename(tmp, dst) }); err != nil {
		return retryable{err}
	}
	if err := e.lockFile(p); err != nil {
		return err
	}
	st, err = e.fs.Stat(dst)
	if err != nil {
		return err
	}
	e.selfWrites[p] = stamp{st.Size(), st.ModTime().UnixNano(), e.clock.Now()}
	e.noteRecent(p, "download")
	return e.db.Put(localdb.Entry{Path: p, Namespace: f.GetNamespaceId(), FileID: id, Version: plan.GetVersionNo(),
		Size: st.Size(), MtimeNs: st.ModTime().UnixNano(), Hash: f.GetContentHash(), Chunks: planChunks(plan)})
}

func planChunks(plan *v1.GetDownloadPlanResponse) []localdb.Chunk {
	out := make([]localdb.Chunk, len(plan.GetChunks()))
	for i, c := range plan.GetChunks() {
		out[i] = localdb.Chunk{Hash: c.GetHash(), Offset: c.GetOffset(), Length: c.GetLength()}
	}
	return out
}

func (e *Engine) fetch(ctx context.Context, plan *v1.GetDownloadPlanResponse, tmp, dst string, reuse map[string]localdb.Chunk) error {
	out, err := e.fs.Create(tmp)
	if err != nil {
		return err
	}
	defer out.Close()
	var old File
	if len(reuse) > 0 {
		if old, err = e.fs.Open(dst); err == nil {
			defer old.Close()
		}
	}
	chunks := plan.GetChunks()
	hashes := make([]chunker.Chunk, len(chunks))
	err = parallel(len(chunks), func(i int) error {
		c := chunks[i]
		want, err := hashing.Parse(c.GetHash())
		if err != nil {
			return err
		}
		hashes[i].Hash = want
		var data []byte
		if loc, ok := reuse[c.GetHash()]; ok && old != nil {
			buf := make([]byte, loc.Length)
			if _, err := old.ReadAt(buf, loc.Offset); (err == nil || errors.Is(err, io.EOF)) && e.chunkID(buf) == want {
				data = buf
			}
		}
		if data == nil {
			var raw []byte
			if err := e.retry(ctx, func() (err error) { raw, err = e.api.GetBlob(ctx, c.GetUrl()); return err }); err != nil {
				return err
			}
			if data, err = e.decode(raw, c.GetEncoding()); err != nil {
				return err
			}
			if int64(len(data)) != c.GetLength() || e.chunkID(data) != want {
				return fmt.Errorf("chunk %s failed verification", c.GetHash())
			}
		}
		_, err = out.WriteAt(data, c.GetOffset())
		return err
	})
	if err != nil {
		return err
	}
	if want := plan.GetFile().GetContentHash(); want != "" && chunker.ContentHash(hashes).String() != want {
		return errors.New("downloaded file failed content-hash verification")
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return out.Close()
}

// keepConflictedCopy renames the locally edited p to a conflicted-copy name and uploads it.
func (e *Engine) keepConflictedCopy(ctx context.Context, p string, inline bool) error {
	now := e.clock.Now()
	var cp string
	for n := 1; ; n++ {
		cp = join(parent(p), names.Conflict(path.Base(p), e.cfg.DeviceName, now, n))
		if _, err := e.fs.Stat(e.abs(cp)); isNotExist(err) {
			break
		}
	}
	if err := e.fs.Rename(e.abs(p), e.abs(cp)); err != nil {
		return err
	}
	e.noteRecent(cp, "conflict")
	e.emit(Event{Kind: ConflictCreated, Path: cp})
	// During a local move it is only queued: handling it now could match it (move detection) to the very
	// file being moved before the state says where that file is.
	if !inline || e.handleLocal(ctx, cp) != nil {
		e.NotifyLocal(cp) // retried from the queue
	}
	return nil
}

// merkleResync compares the synced state with the server's tree (GetTreeHash, one folder at a time, only
// where hashes differ) and applies every difference as a remote change.
func (e *Engine) merkleResync(ctx context.Context) error {
	all, err := e.db.All()
	if err != nil {
		return err
	}
	root := &merkle.Node{IsDir: true}
	dirs := map[string]*merkle.Node{"": root}
	for _, ent := range all { // sorted by path: parents first
		par := dirs[parent(ent.Path)]
		if par == nil {
			continue
		}
		n := &merkle.Node{Name: path.Base(ent.Path), IsDir: ent.IsDir}
		if ent.IsDir {
			dirs[ent.Path] = n
		} else if n.Hash, err = hashing.Parse(ent.Hash); err != nil {
			continue // no valid hash: leave it out so the server's copy is fetched
		}
		par.Children = append(par.Children, n)
	}
	l := &treeLister{ctx: ctx, api: e.api, ids: map[string]string{"": ""}}
	changes, visited, err := merkle.Diff(root, l)
	if err != nil {
		return err
	}
	e.log.Info("merkle resync", "changes", len(changes), "folders_listed", visited)
	for _, c := range changes {
		if c.Kind == merkle.Removed || c.Kind == merkle.TypeChanged {
			if ent, ok, err := e.db.Get(c.Path); err != nil {
				return err
			} else if ok {
				if c.Kind == merkle.Removed { // gone from this path, but maybe moved: move it here too, edits inside and all
					info, err := e.api.Stat(ctx, ent.FileID)
					if err == nil {
						if err := e.applyOne(ctx, ent.FileID, info, false); err != nil {
							return err
						}
						continue
					}
					if err != nil && connect.CodeOf(err) != connect.CodeNotFound {
						return err
					}
				}
				if err := e.removeLocal(ent); err != nil {
					return err
				}
			}
		}
		if c.Kind == merkle.Removed {
			continue
		}
		if err := e.placeAncestors(ctx, l, c.Path); err != nil {
			return err
		}
		id := l.ids[c.Path]
		info, err := e.api.Stat(ctx, id)
		if connect.CodeOf(err) == connect.CodeNotFound {
			continue
		}
		if err != nil {
			return err
		}
		if err := e.applyOne(ctx, id, info, false); err != nil {
			return err
		}
	}
	return nil
}

// placeAncestors applies, top-down, the server's placement of each folder above server path p whose id the
// state database has at another path: a folder moved on the server must move locally before anything inside
// it is placed by its parent's id.
func (e *Engine) placeAncestors(ctx context.Context, l *treeLister, p string) error {
	var chain []string
	for a := parent(p); a != ""; a = parent(a) {
		chain = append(chain, a)
	}
	slices.Reverse(chain)
	for _, a := range chain {
		id := l.ids[a]
		ent, ok, err := e.db.ByFileID(id)
		if err != nil {
			return err
		}
		if !ok || ent.Path == a {
			continue
		}
		info, err := e.api.Stat(ctx, id)
		if connect.CodeOf(err) == connect.CodeNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if err := e.applyOne(ctx, id, info, false); err != nil {
			return err
		}
	}
	return nil
}

// treeLister serves merkle.Diff from GetTreeHash, remembering the id of every path it lists.
type treeLister struct {
	ctx context.Context
	api API
	ids map[string]string
}

func (l *treeLister) Children(p string) ([]merkle.Entry, error) {
	id, ok := l.ids[p]
	if !ok {
		return nil, fmt.Errorf("no folder id for %q", p)
	}
	res, err := l.api.GetTreeHash(l.ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]merkle.Entry, 0, len(res.GetChildren()))
	for _, c := range res.GetChildren() {
		h, err := hashing.Parse(c.GetHash())
		if err != nil {
			return nil, fmt.Errorf("tree hash of %s: %w", c.GetName(), err)
		}
		l.ids[join(p, c.GetName())] = c.GetId()
		out = append(out, merkle.Entry{Name: c.GetName(), IsDir: c.GetIsDir(), Hash: h})
	}
	return out, nil
}
