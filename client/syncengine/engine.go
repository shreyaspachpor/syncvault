// Package syncengine is the desktop client's sync core. Every decision is taken in Step, on one goroutine,
// from explicit state (a local queue, remote flags and timers read from an injected Clock), so the
// simulator (CP7) can drive it deterministically. Goroutines exist only at the edges, the file watcher
// and the change stream, and they only enqueue work.
package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/shreyaspachpor/syncvault/pkg/names"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/internal/ignore"
	"github.com/shreyaspachpor/syncvault/client/internal/logging"
	"github.com/shreyaspachpor/syncvault/client/internal/watcher"
	"github.com/shreyaspachpor/syncvault/client/localdb"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// Spec intervals.
const (
	PollInterval   = 60 * time.Second // ListChanges while the change stream is down
	RescanInterval = time.Hour        // full local walk
	MerkleInterval = 6 * time.Hour    // GetTreeHash resync
	maxAttempts    = 5                // per queued local path, until the next rescan
	MoveWindow     = 2 * time.Second  // a local delete waits this long for a create it could be a move to
	transferPar    = 4                // parallel chunk PUTs/GETs
)

// Config says what to sync and where to keep state.
type Config struct {
	Root      string // the sync folder
	StateDir  string // state.db and logs/
	DeviceID  string
	ServerURL string
	// DeviceName goes into conflicted-copy names; DeviceID when empty.
	DeviceName string
	// Namespace is set for a shared folder's engine (see Syncer); "" is the user's root namespace.
	Namespace string
	// Vault is set when the namespace is an end-to-end encrypted vault.
	Vault *Vault
	// ReadOnly is for a shared folder the user may only view: files are kept read-only on disk, local
	// changes are never sent, and the server's state is put back (local edits survive as conflicted copies).
	ReadOnly bool
}

// API is the server as the engine uses it; *api.Client implements it, and tests and the simulator fake it.
type API interface {
	ListFolder(ctx context.Context, folderID string) ([]*v1.FileInfo, error)
	Stat(ctx context.Context, fileID string) (*v1.FileInfo, error)
	CreateFolder(ctx context.Context, parentID, name string) (*v1.FileInfo, error)
	Delete(ctx context.Context, fileID string) error
	Move(ctx context.Context, fileID, newParentID, newName string) (*v1.FileInfo, error)
	GetDownloadPlan(ctx context.Context, fileID string) (*v1.GetDownloadPlanResponse, error)
	StartUpload(ctx context.Context, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error)
	GetUploadSession(ctx context.Context, id string) (*v1.GetUploadSessionResponse, error)
	CommitUpload(ctx context.Context, id string) (*v1.CommitUploadResponse, error)
	ListChanges(ctx context.Context, since int64) (*v1.ListChangesResponse, error)
	// WatchChanges blocks, calling fn per event, until the stream ends; it always returns an error.
	WatchChanges(ctx context.Context, fn func(*v1.WatchChangesResponse)) error
	GetTreeHash(ctx context.Context, folderID string) (*v1.GetTreeHashResponse, error)
	PutBlob(ctx context.Context, url string, headers map[string]string, body []byte) error
	GetBlob(ctx context.Context, url string) ([]byte, error)
}

// Deps are the engine's collaborators. Only TokenSource is required; the rest default to the real thing
// (OS disk, wall clock, a server client for Config.ServerURL, <StateDir>/state.db, a rotated JSON log).
type Deps struct {
	TokenSource api.TokenSource
	FS          FS
	Clock       Clock
	API         API
	Store       *localdb.DB
	Logger      *slog.Logger
	// Vaults supplies the keys of encrypted shared folders; nil means this client cannot open vaults.
	Vaults VaultKeys
}

// VaultKeys finds a vault's keys. It fails while the user's private key is not unlocked on this computer.
type VaultKeys interface {
	VaultKeys(ctx context.Context, namespace string) (VaultKeyset, error)
}

// VaultRotator is implemented by a VaultKeys that can also rotate a vault's key when a member has left.
type VaultRotator interface {
	RotateIfRequired(ctx context.Context, namespace string) error
}

// Status is what the tray shows.
type Status struct {
	State    string // synced | syncing | paused | offline | error
	Queue    int
	LastSync time.Time
	Errors   []string
	Recent   []Change // newest first, at most 10
}

// Change is one recent sync action.
type Change struct {
	Path   string
	Action string // upload | download | delete | folder | move | conflict
	At     time.Time
}

// EventKind says what an Event is about.
type EventKind int

// Event kinds.
const (
	StateChanged EventKind = iota + 1
	ConflictCreated
	// MountsChanged: a shared-folder mount appeared, moved, went missing on disk or went away (root engine).
	MountsChanged
)

// Event is sent on Events(); Path is set for ConflictCreated.
type Event struct {
	Kind EventKind
	Path string
}

// Engine syncs one folder with one namespace: the user's root, or (under a Syncer) a shared folder.
type Engine struct {
	cfg     Config
	fs      FS
	clock   Clock
	api     API
	db      *localdb.DB
	log     *slog.Logger
	closers []io.Closer
	signal  chan struct{}
	events  chan Event

	// Step goroutine only.
	ign        *ignore.Matcher
	selfWrites map[string]stamp // files the engine wrote, so their watcher echo is not uploaded back
	attempts   map[string]int
	stale      map[string]int    // NOT_FOUND failures per path that did not count as attempts
	moving     map[string]string // file id -> new path, for a Move that failed on the network and is not settled

	mu           sync.Mutex // guards everything below
	queue        []string
	queued       map[string]bool
	paused       bool
	streamUp     bool
	remoteSeq    int64            // newest seq the stream announced for this engine's namespace
	announced    map[string]int64 // newest seq the stream announced, per namespace
	ownNS        string           // this engine's namespace id, once a pulled change has shown it
	pulledSeq    int64            // newest seq applied
	remoteDirty  bool
	needScan     bool
	needResync   bool
	busy         bool
	failures     int
	blockedUntil time.Time
	onLocal      func(rel string)     // set by the Syncer before Run: also told of every settled path
	pendingDel   map[string]time.Time // locally deleted paths held back for MoveWindow, by deadline
	placing      map[string]bool      // file ids moveLocal is settling (Step goroutine only)
	localStreak  int                  // local steps taken while a pull waited (Step goroutine only)
	nextScan     time.Time
	nextMerkle   time.Time
	nextPoll     time.Time
	lastSync     time.Time
	errs         []string
	recent       []Change
	lastState    string
	closeOnce    sync.Once
}

type stamp struct {
	size  int64
	mtime int64
	at    time.Time // when the engine wrote it; the echo comes within seconds, or never (a missed event)
}

// echoWindow is how long a self-write tag waits for its watcher echo.
const echoWindow = time.Minute

// New prepares an engine; Run starts it.
func New(cfg Config, deps Deps) (*Engine, error) {
	if cfg.Root == "" || cfg.StateDir == "" {
		return nil, errors.New("syncengine: Root and StateDir are required")
	}
	if cfg.DeviceName == "" {
		cfg.DeviceName = cfg.DeviceID
	}
	e := &Engine{
		cfg: cfg, fs: deps.FS, clock: deps.Clock, api: deps.API, db: deps.Store, log: deps.Logger,
		signal: make(chan struct{}, 1), events: make(chan Event, 64),
		selfWrites: map[string]stamp{}, attempts: map[string]int{}, stale: map[string]int{}, pendingDel: map[string]time.Time{}, announced: map[string]int64{}, placing: map[string]bool{}, moving: map[string]string{}, queued: map[string]bool{},
		needScan: true, needResync: true, remoteDirty: true,
	}
	if e.fs == nil {
		e.fs = OSFS{}
	}
	if cfg.ReadOnly {
		e.fs = readOnlyFS{e.fs}
	}
	if e.clock == nil {
		e.clock = RealClock{}
	}
	if e.api == nil {
		if deps.TokenSource == nil {
			return nil, errors.New("syncengine: Deps.TokenSource or Deps.API is required")
		}
		e.api = api.New(cfg.ServerURL, deps.TokenSource)
	}
	if e.log == nil {
		l, rot := logging.New(filepath.Join(cfg.StateDir, "logs"), slog.LevelInfo)
		e.log, e.closers = l, append(e.closers, rot)
	}
	if e.db == nil {
		if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
			return nil, err
		}
		db, err := localdb.Open(filepath.Join(cfg.StateDir, "state.db"))
		if err != nil {
			return nil, err
		}
		e.db, e.closers = db, append(e.closers, db)
	}
	if err := e.fs.MkdirAll(cfg.Root); err != nil {
		e.Close()
		return nil, err
	}
	now := e.clock.Now()
	e.nextScan, e.nextMerkle, e.nextPoll = now.Add(RescanInterval), now.Add(MerkleInterval), now.Add(PollInterval)
	e.loadIgnore()
	return e, nil
}

// Close releases what New opened (the state DB and log file when it opened them). Run calls it on return.
func (e *Engine) Close() {
	e.closeOnce.Do(func() {
		for _, c := range e.closers {
			_ = c.Close()
		}
	})
}

// Run syncs until ctx ends, then closes the engine. It returns nil on cancellation.
func (e *Engine) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		e.Close()
	}()
	if osDisk(e.fs) && e.cfg.Namespace == "" { // a share's events come from the root's watcher, see Syncer.notifyMount
		wg.Go(func() {
			if err := watcher.Run(ctx, e.cfg.Root, e.clock, e.watchStat, e.localEvent); err != nil {
				e.addError(fmt.Errorf("file watcher: %w", err))
				e.log.Warn("file watcher failed; relying on the hourly rescan", "err", err)
			}
		})
	}
	wg.Go(func() { e.stream(ctx) })
	for {
		progressed, err := e.Step(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if progressed && err == nil {
			continue
		}
		wait := max(e.nextDeadline().Sub(e.clock.Now()), 10*time.Millisecond)
		select {
		case <-ctx.Done():
			return nil
		case <-e.signal:
		case <-e.clock.After(wait):
		}
	}
}

// stream keeps the WatchChanges stream open, reconnecting with backoff; while it is down Step polls.
func (e *Engine) stream(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := e.api.WatchChanges(ctx, func(m *v1.WatchChangesResponse) {
			e.setStream(true)
			backoff = time.Second
			if !m.GetHeartbeat() {
				e.notifyStream(m.GetNamespaceId(), m.GetSeq())
			}
		})
		e.setStream(false)
		if ctx.Err() != nil {
			return
		}
		e.log.Debug("change stream down", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-e.clock.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (e *Engine) setStream(up bool) {
	e.mu.Lock()
	changed := e.streamUp != up
	e.streamUp = up
	if !up {
		e.nextPoll = e.clock.Now().Add(PollInterval)
	}
	e.mu.Unlock()
	if changed {
		e.updateState()
		e.wake()
	}
}

func (e *Engine) watchStat(rel string) watcher.State {
	st, err := e.fs.Stat(e.abs(rel))
	if err != nil {
		return watcher.State{}
	}
	return watcher.State{Exists: true, IsDir: st.IsDir(), Size: st.Size(), Mtime: st.ModTime()}
}

func (e *Engine) wake() {
	select {
	case e.signal <- struct{}{}:
	default:
	}
}

// NotifyLocal queues a path (relative to Root, "/"-separated) that changed on disk. Safe from any goroutine.
func (e *Engine) NotifyLocal(rel string) {
	e.mu.Lock()
	e.enqueueLocked(rel)
	e.mu.Unlock()
	e.wake()
}

func (e *Engine) enqueueLocked(rel string) {
	if !e.queued[rel] {
		e.queued[rel] = true
		e.queue = append(e.queue, rel)
	}
}

// localEvent handles a path the watcher reports as settled.
func (e *Engine) localEvent(rel string) {
	e.NotifyLocal(rel)
	if e.onLocal != nil {
		e.onLocal(rel)
	}
}

// NotifyRemote records that the server's change log reached seq. Safe from any goroutine.
// notifyStream handles a stream event. The root engine's stream also carries the user's shared namespaces,
// whose seqs are not comparable with its own: a newer seq there only means "pull once".
func (e *Engine) notifyStream(ns string, seq int64) {
	e.mu.Lock()
	fresh := seq > e.announced[ns]
	if fresh {
		e.announced[ns] = seq
	}
	own := e.cfg.Namespace != "" || (e.ownNS != "" && ns == e.ownNS)
	if fresh && !own {
		e.remoteDirty = true
	}
	e.mu.Unlock()
	if own {
		e.NotifyRemote(seq)
	} else if fresh {
		e.wake()
	}
}

// NotifyRemote records that the server has reached seq, so the engine pulls if it is behind.
func (e *Engine) NotifyRemote(seq int64) {
	e.mu.Lock()
	e.remoteSeq = max(e.remoteSeq, seq)
	if seq > e.pulledSeq {
		e.remoteDirty = true
	}
	e.mu.Unlock()
	e.wake()
}

// Pause stops syncing after the current step; changes keep being collected.
func (e *Engine) Pause() {
	e.mu.Lock()
	e.paused = true
	e.mu.Unlock()
	e.updateState()
}

// Resume undoes Pause.
func (e *Engine) Resume() {
	e.mu.Lock()
	e.paused = false
	e.mu.Unlock()
	e.updateState()
	e.wake()
}

// Events delivers state changes and new conflicts. It is buffered; events are dropped when it is full.
func (e *Engine) Events() <-chan Event { return e.events }

func (e *Engine) emit(ev Event) {
	select {
	case e.events <- ev:
	default:
	}
}

// Status reports the engine's state.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	q := len(e.queue)
	if e.busy {
		q++
	}
	return Status{State: e.stateLocked(), Queue: q, LastSync: e.lastSync, Errors: slices.Clone(e.errs), Recent: slices.Clone(e.recent)}
}

func (e *Engine) stateLocked() string {
	switch {
	case e.paused:
		return "paused"
	case e.failures > 0:
		return "error"
	case !e.streamUp:
		return "offline"
	case e.busy || len(e.queue) > 0 || e.remoteDirty || e.needScan || e.needResync:
		return "syncing"
	}
	return "synced"
}

func (e *Engine) updateState() {
	e.mu.Lock()
	s := e.stateLocked()
	changed := s != e.lastState
	e.lastState = s
	e.mu.Unlock()
	if changed {
		e.emit(Event{Kind: StateChanged})
	}
}

// Conflicts lists the synced paths that are conflicted copies.
func (e *Engine) Conflicts() []string {
	all, err := e.db.All()
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range all {
		if names.IsConflict(path.Base(ent.Path)) {
			out = append(out, ent.Path)
		}
	}
	return out
}

func (e *Engine) addError(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.errs = append(e.errs, err.Error())
	if len(e.errs) > 10 {
		e.errs = e.errs[len(e.errs)-10:]
	}
}

func (e *Engine) noteRecent(p, action string) {
	e.log.Debug("synced", "path", p, "action", action)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock.Now()
	e.recent = append([]Change{{Path: p, Action: action, At: now}}, e.recent...)
	if len(e.recent) > 10 {
		e.recent = e.recent[:10]
	}
	e.lastSync = now
}

func (e *Engine) nextDeadline() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	d := e.nextScan
	if e.nextMerkle.Before(d) {
		d = e.nextMerkle
	}
	if !e.streamUp && e.nextPoll.Before(d) {
		d = e.nextPoll
	}
	if e.blockedUntil.After(e.clock.Now()) && e.blockedUntil.Before(d) {
		d = e.blockedUntil
	}
	for _, t := range e.pendingDel {
		if t.Before(d) {
			d = t
		}
	}
	return d
}

// Step does one unit of work: a local scan, a remote catch-up, or one queued local path, in that order.
// It reports whether it did anything. Errors are also recorded in Status and retried after a backoff.
func (e *Engine) Step(ctx context.Context) (progressed bool, err error) {
	defer e.updateState()
	now := e.clock.Now()
	e.mu.Lock()
	if e.paused || now.Before(e.blockedUntil) {
		e.mu.Unlock()
		return false, nil
	}
	if !now.Before(e.nextScan) {
		e.needScan, e.nextScan = true, now.Add(RescanInterval)
	}
	if !now.Before(e.nextMerkle) {
		e.needResync, e.nextMerkle = true, now.Add(MerkleInterval)
	}
	if !e.streamUp && !now.Before(e.nextPoll) {
		e.remoteDirty, e.nextPoll = true, now.Add(PollInterval)
	}
	e.busy = true
	e.mu.Unlock()

	progressed, op, err := e.work(ctx)

	e.mu.Lock()
	defer e.mu.Unlock()
	e.busy = false
	if err != nil {
		e.failures++
		e.blockedUntil = now.Add(min(time.Second<<min(e.failures-1, 6), time.Minute))
		e.errs = append(e.errs, err.Error())
		if len(e.errs) > 10 {
			e.errs = e.errs[len(e.errs)-10:]
		}
		e.log.Warn("sync step failed", "op", op, "code", connect.CodeOf(err).String(), "failures", e.failures)
		e.log.Debug("sync step failed", "op", op, "err", err)
		return progressed, err
	}
	e.failures = 0
	if !progressed {
		e.errs = nil
	}
	return progressed, nil
}

func (e *Engine) work(ctx context.Context) (bool, string, error) {
	e.mu.Lock()
	scan, resync, dirty := e.needScan, e.needResync, e.remoteDirty
	e.needScan, e.remoteDirty = false, false
	e.mu.Unlock()
	if scan {
		return true, "scan", e.scan()
	}
	// Local first: queued local changes (a folder move made offline, say) reach the server before the pull applies
	// other devices' changes, so the server's order decides conflicts and a rejected move is undone before the
	// pull places anything inside the displaced folder. localStreak keeps a busy folder from starving the pull.
	if (resync || dirty) && e.localFirst() {
		e.mu.Lock()
		e.remoteDirty = e.remoteDirty || dirty
		e.mu.Unlock()
		resync, dirty = false, false
	}
	if resync || dirty {
		e.localStreak = 0
		err := e.syncRemote(ctx, resync)
		if err != nil {
			e.mu.Lock()
			e.remoteDirty = true
			e.mu.Unlock()
		}
		return true, "remote", err
	}
	e.mu.Lock()
	var due []string // held-back deletes that no move claimed; sorted so runs replay exactly
	for p, t := range e.pendingDel {
		if !e.clock.Now().Before(t) {
			due = append(due, p)
		}
	}
	slices.Sort(due)
	for _, p := range due {
		e.enqueueLocked(p)
	}
	if len(e.queue) == 0 {
		e.mu.Unlock()
		return false, "", nil
	}
	p := e.queue[0]
	e.queue = e.queue[1:]
	delete(e.queued, p)
	e.mu.Unlock()
	if err := e.handleLocal(ctx, p); err != nil && !errors.Is(err, errMovedAside) && !errors.Is(err, errMoveUndone) {
		if connect.CodeOf(err) == connect.CodeNotFound { // a folder we know was deleted elsewhere: pull before retrying
			e.mu.Lock()
			e.remoteDirty = true
			e.mu.Unlock()
			e.localStreak = maxLocalStreak
			if e.stale[p]++; e.stale[p] <= maxAttempts { // the pull fixes this: it is not a failed attempt
				e.attempts[p]--
			}
		}
		e.attempts[p]++
		if e.attempts[p] < maxAttempts {
			e.mu.Lock()
			e.enqueueLocked(p)
			e.mu.Unlock()
		} else {
			delete(e.attempts, p)
			err = fmt.Errorf("giving up on %s until the next rescan: %w", p, err)
		}
		return true, "local", err
	}
	delete(e.attempts, p)
	delete(e.stale, p)
	return true, "local", nil
}

// abs turns a relative "/" path into a path on disk.
func (e *Engine) abs(rel string) string { return filepath.Join(e.cfg.Root, filepath.FromSlash(rel)) }

func (e *Engine) loadIgnore() {
	var lines []string
	if f, err := e.fs.Open(e.abs(".syncvaultignore")); err == nil {
		b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
		_ = f.Close()
		lines = splitLines(string(b))
	}
	e.ign = ignore.New(ignore.Defaults, lines)
}

func splitLines(s string) []string {
	var out []string
	for len(s) > 0 {
		i := 0
		for i < len(s) && s[i] != '\n' {
			i++
		}
		out = append(out, s[:i])
		if i < len(s) {
			i++
		}
		s = s[i:]
	}
	return out
}

func parent(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func isNotExist(err error) bool { return errors.Is(err, os.ErrNotExist) }

// maxLocalStreak is how many queued local paths run ahead of a waiting pull before the pull goes first.
const maxLocalStreak = 200

// localFirst reports whether a pull should wait for a possible local folder move: a queued path that is a new folder
// holding every child of a synced folder that is gone from disk (a folder merely missing is not enough: it may be a
// delete, and the pull must come first). Such
// a Move must reach the server before the pull applies other devices' moves, so the server's order decides
// conflicts and a rejected move is undone before the pull places anything in the displaced folder. Plain file
// work never delays a pull, and a pull waits for at most maxLocalStreak steps.
func (e *Engine) localFirst() bool {
	if e.localStreak >= maxLocalStreak {
		return false
	}
	e.mu.Lock()
	paths := slices.Clone(e.queue)
	e.mu.Unlock()
	for _, p := range paths {
		_, known, err := e.db.Get(p)
		st, serr := e.fs.Stat(e.abs(p))
		if err != nil || known || serr != nil || !st.IsDir() {
			continue
		}
		if _, ok, err := e.moveSource(p); err == nil && ok {
			e.localStreak++
			return true
		}
	}
	return false
}
