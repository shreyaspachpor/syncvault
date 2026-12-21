package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/localdb"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// RoleInterval is how often the Syncer re-reads the user's shares, to notice role changes.
const RoleInterval = time.Minute

// mountMarker, inside a mount's folder, holds its namespace id so the root engine recognises the folder after
// the user renames or moves it.
const mountMarker = ".syncvault/mount"

// vaultMarker, inside an encrypted vault's folder, keeps the root engine from ever uploading what is in it: the
// files there are decrypted plaintext, and the root namespace is not encrypted. It stays after the user loses
// the vault (or while it is locked), so leftover edits stay local instead of leaking to the server.
const vaultMarker = ".syncvault/vault"

// readOnlyFS is the disk of a view-only shared folder: files are read-only, so the engine makes a file
// writable before replacing or removing it (Windows refuses both on a read-only file).
type readOnlyFS struct{ FS }

func (r readOnlyFS) unlock(name string) {
	if st, err := r.Stat(name); err == nil && !st.IsDir() {
		_ = r.Chmod(name, st.Mode().Perm()|0o200)
	}
}

func (r readOnlyFS) Rename(a, b string) error { r.unlock(b); return r.FS.Rename(a, b) }
func (r readOnlyFS) Remove(n string) error    { r.unlock(n); return r.FS.Remove(n) }

func osDisk(f FS) bool {
	if r, ok := f.(readOnlyFS); ok {
		f = r.FS
	}
	_, ok := f.(OSFS)
	return ok
}

// lockFile makes a file the engine wrote read-only, in a view-only shared folder.
func (e *Engine) lockFile(p string) error {
	if !e.cfg.ReadOnly {
		return nil
	}
	st, err := e.fs.Stat(e.abs(p))
	if err != nil {
		return err
	}
	return e.fs.Chmod(e.abs(p), st.Mode().Perm()&^0o222)
}

// mountUnder returns the mount that p lies inside (not p itself), if any. Only the root engine has mounts.
func (e *Engine) mountUnder(p string) bool {
	if e.cfg.Namespace != "" {
		return false
	}
	ms, err := e.db.Mounts()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(ms, func(m localdb.Mount) bool { return strings.HasPrefix(p, m.Path+"/") })
}

// hasVaultMarker reports whether folder p holds vaultMarker (root engine only).
func (e *Engine) hasVaultMarker(p string) bool {
	if e.cfg.Namespace != "" {
		return false
	}
	_, err := e.fs.Stat(e.abs(join(p, vaultMarker)))
	return err == nil
}

// underVault reports whether a folder above p holds vaultMarker: p is plaintext from a vault, never uploaded by
// the root engine.
func (e *Engine) underVault(p string) bool {
	for q := path.Dir(p); q != "." && q != "/" && q != ""; q = path.Dir(q) {
		if e.hasVaultMarker(q) {
			return true
		}
	}
	return false
}

func (e *Engine) isMount(fileID string) bool {
	if e.cfg.Namespace != "" {
		return false
	}
	ms, _ := e.db.Mounts()
	return slices.ContainsFunc(ms, func(m localdb.Mount) bool { return m.FileID == fileID })
}

// markMount records that folder p (id) stands for shared namespace ns. Entries the root engine had below it
// (a folder the user just shared) are dropped from its state; the files stay on disk for the share's engine
// to adopt.
func (e *Engine) markMount(p, id, ns string) error {
	if err := e.db.PutMount(id, ns); err != nil {
		return err
	}
	if err := e.db.DeleteBelow(p); err != nil {
		return err
	}
	e.emit(Event{Kind: MountsChanged})
	return nil
}

// moveMount turns a new folder holding a mount's marker, while that mount's folder is missing, into a move of
// the mount (the user renamed or moved the shared folder).
func (e *Engine) moveMount(ctx context.Context, p string) (bool, error) {
	if e.cfg.Namespace != "" {
		return false, nil
	}
	f, err := e.fs.Open(e.abs(join(p, mountMarker)))
	if err != nil {
		return false, nil //nolint:nilerr // no marker: an ordinary folder
	}
	b, err := io.ReadAll(io.LimitReader(f, 256))
	_ = f.Close()
	if err != nil {
		return false, err
	}
	ns := strings.TrimSpace(string(b))
	ms, err := e.db.Mounts()
	if err != nil {
		return false, err
	}
	for _, m := range ms {
		if m.Namespace != ns || m.Path == p {
			continue
		}
		if _, err := e.fs.Stat(e.abs(m.Path)); !isNotExist(err) {
			return false, nil // the mount is still there: this is a copy, synced as an ordinary folder
		}
		ent, ok, err := e.db.Get(m.Path)
		if err != nil || !ok {
			return false, err
		}
		moved, err := e.moveTo(ctx, ent, p)
		if moved {
			e.emit(Event{Kind: MountsChanged})
		}
		return moved, err
	}
	return false, nil
}

// restore undoes a local change in a view-only shared folder: the server's state comes back, and a local
// edit is kept beside it as a conflicted copy that is never uploaded.
func (e *Engine) restore(ctx context.Context, p string, st fs.FileInfo, ent localdb.Entry, known, exists bool) error {
	switch {
	case !known:
		if exists {
			e.log.Debug("not uploaded: the shared folder is view-only", "path", p)
		}
		return nil
	case exists && ent.IsDir && st.IsDir():
		return nil
	case exists && !ent.IsDir && !st.IsDir():
		if st.Size() == ent.Size && st.ModTime().UnixNano() == ent.MtimeNs {
			return nil
		}
		return e.download(ctx, ent.FileID, p) // keeps the edit as a conflicted copy first
	case exists: // replaced by the other type: keep what is there, then bring the original back
		if err := e.keepConflictedCopy(ctx, p, false); err != nil {
			return err
		}
	}
	if _, err := e.fs.Stat(e.cfg.Root); err != nil {
		return errRootGone
	}
	if err := e.db.DeleteTree(p); err != nil {
		return err
	}
	e.mu.Lock()
	e.needResync = true // the Merkle resync downloads what the state no longer has
	e.mu.Unlock()
	return nil
}

var errRootGone = errors.New("the sync folder is missing; nothing is deleted until it is back")

// SharedAPI is the server as the Syncer uses it; *api.Client implements it.
type SharedAPI interface {
	API
	Namespace(ns string) *api.Client
	ListSharedWithMe(ctx context.Context) ([]*v1.SharedFolder, error)
}

// Syncer keeps Config.Root in sync with the user's root namespace and with every shared folder mounted in
// it: one engine for the root, and one per mount, rooted at the mount's folder with its own state under
// <StateDir>/shares/<namespace>. View-only mounts run read-only.
type Syncer struct {
	cfg    Config
	deps   Deps
	api    SharedAPI
	root   *Engine
	events chan Event

	mu     sync.Mutex
	kids   map[string]*mountEngine // by namespace
	roles  map[string]string
	enc    map[string]bool   // namespaces that are encrypted vaults
	failed map[string]string // namespace -> why its engine is not running (a locked vault, say), for Status

	watchMu sync.Mutex         // not mu: reconcile holds that during network calls, which would stall the watcher
	watched map[string]*Engine // running shares by path in the root
}

type mountEngine struct {
	e      *Engine
	path   string // the mount's path in the root
	ro     bool
	cancel context.CancelFunc
	done   chan struct{}
}

// NewSyncer prepares the root engine; Run starts it and the shared folders' engines.
func NewSyncer(cfg Config, deps Deps) (*Syncer, error) {
	if deps.API == nil {
		if deps.TokenSource == nil {
			return nil, errors.New("syncengine: Deps.TokenSource or Deps.API is required")
		}
		deps.API = api.New(cfg.ServerURL, deps.TokenSource)
	}
	sa, ok := deps.API.(SharedAPI)
	if !ok {
		return nil, errors.New("syncengine: the API cannot address shared folders")
	}
	cfg.Namespace, cfg.ReadOnly, cfg.Vault = "", false, nil
	root, err := New(cfg, deps)
	if err != nil {
		return nil, err
	}
	s := &Syncer{cfg: cfg, deps: deps, api: sa, root: root, events: make(chan Event, 64),
		kids: map[string]*mountEngine{}, roles: map[string]string{}, enc: map[string]bool{}, failed: map[string]string{}, watched: map[string]*Engine{}}
	root.onLocal = s.notifyMount
	return s, nil
}

// notifyMount passes a settled path inside a shared folder to that share's engine. Shares have no watcher of their
// own: on Windows, stopping a watch nested in another silences the outer one (syncthing/notify), so local edits
// went unnoticed until the hourly rescan. A share not running yet misses nothing: it scans when it starts.
func (s *Syncer) notifyMount(rel string) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	for p, e := range s.watched {
		if in, ok := strings.CutPrefix(rel, p+"/"); ok {
			e.NotifyLocal(in)
		}
	}
}

func (s *Syncer) setWatched(p string, e *Engine) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	if e == nil {
		delete(s.watched, p)
		return
	}
	s.watched[p] = e
}

// Root is the engine for the user's own namespace.
func (s *Syncer) Root() *Engine { return s.root }

// Run syncs until ctx ends.
func (s *Syncer) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.root.Run(ctx) }()
	defer s.stopAll()
	s.reconcile(ctx, true)
	tick := time.NewTicker(RoleInterval)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return err
		case ev := <-s.root.Events():
			if ev.Kind == MountsChanged {
				s.reconcile(ctx, false)
			} else {
				s.forward(ev)
			}
		case <-tick.C:
			s.reconcile(ctx, true)
		}
	}
}

func (s *Syncer) forward(ev Event) {
	select {
	case s.events <- ev:
	default:
	}
}

// reconcile starts, restarts and stops shared-folder engines to match the root's mounts and the user's roles.
func (s *Syncer) reconcile(ctx context.Context, refreshRoles bool) {
	ms, err := s.root.db.Mounts()
	if err != nil {
		s.root.log.Warn("shared folders: reading mounts", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unknown := slices.ContainsFunc(ms, func(m localdb.Mount) bool { _, ok := s.roles[m.Namespace]; return !ok })
	if refreshRoles || unknown {
		if list, err := s.api.ListSharedWithMe(ctx); err != nil {
			s.root.log.Warn("shared folders: listing roles", "err", err)
		} else {
			s.roles = map[string]string{}
			s.enc = map[string]bool{}
			for _, f := range list {
				s.roles[f.GetNamespaceId()] = f.GetRole()
				s.enc[f.GetNamespaceId()] = f.GetEncrypted()
			}
		}
	}
	want := map[string]localdb.Mount{}
	for _, m := range ms {
		want[m.Namespace] = m
	}
	for ns, k := range s.kids {
		m, ok := want[ns]
		_, statErr := s.root.fs.Stat(s.root.abs(m.Path))
		if ok && m.Path == k.path && s.readOnly(ns) == k.ro && statErr == nil {
			continue
		}
		k.stop()
		delete(s.kids, ns)
		if !ok {
			s.detach(ns, k.path)
		}
	}
	for ns := range s.failed {
		if _, ok := want[ns]; !ok {
			delete(s.failed, ns)
		}
	}
	// Shares lost while their engine was not running (the client was off, or a vault was locked) still have
	// files on disk from before: clean them up the same way.
	if des, err := os.ReadDir(filepath.Join(s.cfg.StateDir, "shares")); err == nil {
		for _, de := range des {
			ns := de.Name()
			if _, ok := want[ns]; ok {
				continue
			}
			if _, ok := s.kids[ns]; ok {
				continue
			}
			if p, err := os.ReadFile(filepath.Join(s.stateDir(ns), "path")); err == nil { //nolint:gosec // our state dir
				s.detach(ns, string(p))
			}
		}
	}
	for ns, m := range want {
		if _, ok := s.kids[ns]; ok {
			continue
		}
		if _, err := s.root.fs.Stat(s.root.abs(m.Path)); isNotExist(err) && s.root.holding(m.Path) {
			continue // maybe renamed: re-creating it now would make the rename look like a copy; the root re-signals
		}
		if err := s.start(ctx, m); err != nil {
			s.failed[ns] = fmt.Sprintf("%s: %v", m.Path, err)
			s.root.log.Warn("shared folder not started", "path", m.Path, "err", err)
			continue
		}
		delete(s.failed, ns)
	}
}

// readOnly is true unless the user is known to be the share's owner or an editor.
func (s *Syncer) readOnly(ns string) bool {
	r := s.roles[ns]
	return r != "owner" && r != "editor"
}

func (s *Syncer) stateDir(ns string) string { return filepath.Join(s.cfg.StateDir, "shares", ns) }

func (s *Syncer) start(ctx context.Context, m localdb.Mount) error {
	var vault *Vault
	if s.enc[m.Namespace] {
		if s.deps.Vaults == nil {
			return errors.New("this is an encrypted vault and this client has no keys")
		}
		ns, vk := m.Namespace, s.deps.Vaults
		refresh := func(ctx context.Context) (VaultKeyset, error) { return vk.VaultKeys(ctx, ns) }
		set, err := refresh(ctx)
		if err != nil {
			return fmt.Errorf("vault is locked: %w", err)
		}
		vault = NewVault(ns, set, refresh)
		if rot, ok := vk.(VaultRotator); ok && !s.readOnly(ns) {
			vault.Rotate = func(ctx context.Context) error { return rot.RotateIfRequired(ctx, ns) }
			if set.RotationRequired { // a member left while we were away: rotate now, not at the first upload
				if err := vault.Rotate(ctx); err == nil {
					_, _ = vault.refresh(ctx)
				}
			}
		}
	}
	fsys := s.root.fs
	abs := s.root.abs(m.Path)
	dir := s.stateDir(m.Namespace)
	if _, err := fsys.Stat(abs); isNotExist(err) {
		// Deleted on this computer: fetch it again rather than delete the share for everyone.
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	if err := fsys.MkdirAll(filepath.Join(abs, filepath.FromSlash(path.Dir(mountMarker)))); err != nil {
		return err
	}
	if err := writeFile(fsys, filepath.Join(abs, filepath.FromSlash(mountMarker)), m.Namespace); err != nil {
		return err
	}
	if vault != nil {
		if err := writeFile(fsys, filepath.Join(abs, filepath.FromSlash(vaultMarker)), m.Namespace); err != nil {
			return err
		}
	}
	ro := s.readOnly(m.Namespace)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "path"), []byte(m.Path), 0o600); err != nil { // for detach
		return err
	}
	if was, _ := os.ReadFile(filepath.Join(dir, "mode")); string(was) != modeName(ro) { //nolint:gosec // our state dir
		setModes(fsys, abs, ro)
		if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(modeName(ro)), 0o600); err != nil {
			return err
		}
	}
	cfg := s.cfg
	cfg.Root, cfg.StateDir, cfg.Namespace, cfg.ReadOnly, cfg.Vault = abs, dir, m.Namespace, ro, vault
	e, err := New(cfg, Deps{API: s.api.Namespace(m.Namespace), FS: s.deps.FS, Clock: s.deps.Clock,
		Logger: s.root.log.With(slog.String("share", m.Path))})
	if err != nil {
		return err
	}
	s.setWatched(m.Path, e)
	kctx, cancel := context.WithCancel(ctx)
	k := &mountEngine{e: e, path: m.Path, ro: ro, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(k.done)
		defer s.setWatched(m.Path, nil)
		if err := e.Run(kctx); err != nil {
			s.root.log.Warn("shared folder stopped", "path", m.Path, "err", err)
		}
	}()
	go func() {
		for {
			select {
			case <-k.done:
				return
			case ev := <-e.Events():
				s.forward(ev)
			}
		}
	}()
	s.kids[m.Namespace] = k
	s.root.log.Info("syncing shared folder", "path", m.Path, "read_only", ro)
	return nil
}

func (k *mountEngine) stop() {
	k.cancel()
	<-k.done
}

func (s *Syncer) stopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ns, k := range s.kids {
		k.stop()
		delete(s.kids, ns)
	}
}

// detach cleans up after a share the user no longer has: synced, unchanged files go; local edits stay and
// are handed to the root engine, which syncs them into the user's own folder. A vault's edits stay local only.
func (s *Syncer) detach(ns, p string) {
	fsys, abs, dir := s.root.fs, s.root.abs(p), s.stateDir(ns)
	if db, err := localdb.Open(filepath.Join(dir, "state.db")); err == nil {
		all, _ := db.All()
		_ = db.Close()
		slices.Reverse(all) // children first
		for _, ent := range all {
			n := filepath.Join(abs, filepath.FromSlash(ent.Path))
			st, err := fsys.Stat(n)
			switch {
			case err != nil:
			case ent.IsDir:
				_ = fsys.Remove(n) // fails while edits remain inside
			case !st.IsDir() && st.Size() == ent.Size && st.ModTime().UnixNano() == ent.MtimeNs:
				_ = readOnlyFS{fsys}.Remove(n)
			}
		}
	}
	_ = os.RemoveAll(dir)
	if s.root.hasVaultMarker(p) {
		if des, _ := fsys.ReadDir(abs); len(des) > 1 { // more than .syncvault: local edits to plaintext
			s.root.log.Warn("left encrypted vault; local edits kept on this computer only, not synced", "path", p)
			return // the marker stays, so the root engine never uploads them
		}
	}
	removeTree(fsys, filepath.Join(abs, ".syncvault"))
	_ = fsys.Remove(abs)
	s.root.NotifyLocal(p)
	s.root.log.Info("left shared folder", "path", p)
}

// removeTree removes a small tree (the engine's own .syncvault folder) through FS.
func removeTree(fsys FS, dir string) {
	des, _ := fsys.ReadDir(dir)
	for _, de := range des {
		n := filepath.Join(dir, de.Name())
		if de.IsDir() {
			removeTree(fsys, n)
		} else {
			_ = fsys.Remove(n)
		}
	}
	_ = fsys.Remove(dir)
}

func modeName(ro bool) string {
	if ro {
		return "read-only"
	}
	return "read-write"
}

// setModes makes every file in a shared folder read-only, or writable again, when the user's role changes.
func setModes(fsys FS, dir string, ro bool) {
	des, _ := fsys.ReadDir(dir)
	for _, de := range des {
		n := filepath.Join(dir, de.Name())
		if de.Name() == ".syncvault" {
			continue
		}
		st, err := fsys.Stat(n)
		switch {
		case err != nil:
		case st.IsDir():
			setModes(fsys, n, ro)
		case ro:
			_ = fsys.Chmod(n, st.Mode().Perm()&^0o222)
		default:
			_ = fsys.Chmod(n, st.Mode().Perm()|0o200)
		}
	}
}

func writeFile(fsys FS, name, content string) error {
	f, err := fsys.Create(name)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, content); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Events merges every engine's events (state changes, conflicts).
func (s *Syncer) Events() <-chan Event { return s.events }

// Pause pauses every engine.
func (s *Syncer) Pause() { s.each(func(e *Engine) { e.Pause() }) }

// Resume resumes every engine.
func (s *Syncer) Resume() { s.each(func(e *Engine) { e.Resume() }) }

func (s *Syncer) each(fn func(*Engine)) {
	fn(s.root)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.kids {
		fn(k.e)
	}
}

// Status combines the engines: the worst state, the total queue, the newest sync, all errors and the most
// recent changes (paths of shared folders prefixed with the mount's path).
func (s *Syncer) Status() Status {
	out := s.root.Status()
	s.mu.Lock()
	defer s.mu.Unlock()
	rank := map[string]int{"synced": 0, "syncing": 1, "offline": 2, "paused": 3, "error": 4}
	for _, msg := range s.failed {
		out.Errors = append(out.Errors, msg)
	}
	for _, k := range s.kids {
		st := k.e.Status()
		if rank[st.State] > rank[out.State] {
			out.State = st.State
		}
		out.Queue += st.Queue
		if st.LastSync.After(out.LastSync) {
			out.LastSync = st.LastSync
		}
		for _, msg := range st.Errors {
			out.Errors = append(out.Errors, fmt.Sprintf("%s: %s", k.path, msg))
		}
		for _, c := range st.Recent {
			c.Path = join(k.path, c.Path)
			out.Recent = append(out.Recent, c)
		}
	}
	slices.SortStableFunc(out.Recent, func(a, b Change) int { return b.At.Compare(a.At) })
	out.Recent = out.Recent[:min(len(out.Recent), 10)]
	return out
}

// Conflicts lists conflicted copies in the root and in every shared folder.
func (s *Syncer) Conflicts() []string {
	out := s.root.Conflicts()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.kids {
		for _, c := range k.e.Conflicts() {
			out = append(out, join(k.path, c))
		}
	}
	slices.Sort(out)
	return out
}
