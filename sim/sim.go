// Package sim is the deterministic multi-device sync simulator. Run drives the real sync engine
// (client/syncengine) for 3 to 5 devices against the in-memory server model (client/syncengine/memserver),
// with every source of randomness drawn from one seed. It must run inside a testing/synctest bubble: the
// clock is the bubble's fake time, and the engines are stepped one at a time, so goroutine scheduling cannot
// change the outcome and a seed replays exactly.
package sim

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/localdb"
	"github.com/shreyaspachpor/syncvault/client/syncengine"
	"github.com/shreyaspachpor/syncvault/client/syncengine/memserver"
	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

const root = "/sync"

// Fault and action probabilities, per decision.
const (
	pDropRequest  = 0.03 // the request never reaches the server
	pDropResponse = 0.03 // the server applied it (a commit, say) but the reply is lost, as in a restart
	pBlobFail     = 0.03 // a chunk PUT/GET fails
	pMissEvent    = 0.05 // the OS watcher misses an event (the hourly rescan catches it)
	pNotify       = 0.7  // a device hears about new server changes before its next step (else: delayed)
	opsMin        = 40
	opsMax        = 120
)

// Debug receives, when set, the trace of every API call as it happens (SIM_TRACE=1 in the tests).
var Debug io.Writer

// Result summarises a run.
type Result struct {
	Seed    uint64
	Devices int
	Ops     int
	Trace   [32]byte // hash of every API call made, to check replays
	Faults  map[string]int
	Vault   bool // the namespace was an end-to-end encrypted vault
}

// world is one simulation.
type world struct {
	seed    uint64
	rng     *rand.Rand
	srv     *memserver.Server
	devs    []*device
	trace   io.Writer
	traceH  interface{ Sum([]byte) []byte }
	faults  map[string]int
	writes  int
	pending map[string]int // content hash -> devices still holding it as their latest unsynced local write
	ctx     context.Context
	keys    []crypto.Key // set for the seeds that run a vault (every second seed): the namespace is end-to-end encrypted; one key per epoch
	krng    *rand.Rand   // a separate stream for keys, so choosing a vault or rotating does not change what the devices do
	// written maps a written content's identity to its bytes, to look up its server hash under every epoch.
	written map[string][]byte
}

type device struct {
	w       *world
	name    string
	skew    time.Duration
	fs      *diskFS
	db      *localdb.DB
	api     *faulty
	e       *syncengine.Engine
	offline bool
	mine    map[string]bool // content hashes this device wrote that the user has not since overwritten or deleted
	kp      crypto.KeyPair  // vault seeds: the device's own key pair; the vault key reaches it sealed to the public half
	sealed  [][]byte        // the vault key of each epoch (index epoch-1), sealed to kp.Public: what the server would hold for this member
}

// newWorld builds a world of n devices (n == 0: 3 to 5, from the seed), all online and empty. close releases it.
func newWorld(ctx context.Context, seed uint64, n int) (w *world, closeWorld func(), err error) {
	h := sha256.New()
	var tw io.Writer = h
	if Debug != nil {
		tw = io.MultiWriter(h, Debug)
	}
	w = &world{seed: seed, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), //nolint:gosec // seeded on purpose: runs must replay
		trace: tw, traceH: h,
		faults: map[string]int{}, pending: map[string]int{}, ctx: ctx}
	w.srv = memserver.New(time.Now)
	w.written = map[string][]byte{}
	if seed%2 == 0 {
		w.krng = rand.New(rand.NewPCG(seed, 0x7a17)) //nolint:gosec // seeded on purpose: runs must replay
		vk := w.newKey()
		w.keys = []crypto.Key{vk}
		w.srv.SetVault(vk)
	}
	if n == 0 {
		n = 3 + w.rng.IntN(3)
	}
	var dbs []*localdb.DB
	closeWorld = func() {
		for _, db := range dbs {
			_ = db.Close()
		}
	}
	for i := range n {
		d := &device{w: w, name: fmt.Sprintf("dev%d", i), skew: time.Duration(w.rng.IntN(600)-300) * time.Second,
			mine: map[string]bool{}}
		d.fs = &diskFS{MemFS: syncengine.NewMemFS(d.now)}
		if w.keys != nil {
			// The owner seals the vault key to each device's public key, as sharing a vault does.
			if d.kp, err = crypto.GenerateKeyPairFrom(rngReader{w.krng}); err != nil {
				return nil, closeWorld, err
			}
			if err = d.seal(w.keys[0]); err != nil {
				return nil, closeWorld, err
			}
		}
		db, err := localdb.Open(":memory:")
		if err != nil {
			return nil, closeWorld, err
		}
		dbs = append(dbs, db)
		d.db = db
		d.api = &faulty{API: w.srv.API(d.name), d: d, tries: map[string]int{}}
		if err := d.boot(); err != nil {
			return nil, closeWorld, err
		}
		w.devs = append(w.devs, d)
	}
	return w, closeWorld, nil
}

// Run simulates one seed. Call it inside synctest.Test.
func Run(ctx context.Context, seed uint64) (Result, error) {
	w, closeWorld, err := newWorld(ctx, seed, 0)
	defer closeWorld()
	if err != nil {
		return Result{}, err
	}
	ops := opsMin + w.rng.IntN(opsMax-opsMin)
	for range ops {
		w.op()
		for _, d := range w.devs {
			if w.rng.Float64() < pNotify {
				d.e.NotifyRemote(w.srv.Seq())
			}
		}
		for range 1 + w.rng.IntN(6) {
			d := w.devs[w.rng.IntN(len(w.devs))]
			_, _ = d.e.Step(ctx) // failures are part of the run; the engine records and retries them
		}
		time.Sleep(time.Duration(w.rng.IntN(3000)) * time.Millisecond)
	}
	if err := w.quiesce(); err != nil {
		return w.result(ops), err
	}
	return w.result(ops), w.check()
}

// rngReader feeds a seeded generator to crypto's key generation.
type rngReader struct{ r *rand.Rand }

func (r rngReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r.r.Uint32()) //nolint:gosec // truncation to a byte is intended
	}
	return len(p), nil
}

func (w *world) newKey() crypto.Key {
	var k crypto.Key
	for i := range k {
		k[i] = byte(w.krng.Uint32()) //nolint:gosec // truncation to a byte is intended
	}
	return k
}

// seal gives the device a copy of the vault key of the next epoch.
func (d *device) seal(k crypto.Key) error {
	s, err := crypto.SealVaultKey(d.kp.Public, k)
	d.sealed = append(d.sealed, s)
	return err
}

// keyset opens every epoch's key the server has for this device up to the server's current epoch.
func (d *device) keyset(_ context.Context) (syncengine.VaultKeyset, error) {
	if d.offline && !d.api.calm {
		return syncengine.VaultKeyset{}, errUnavailable
	}
	set := syncengine.VaultKeyset{Epoch: d.w.srv.Epoch(), Keys: map[uint32]crypto.Key{}, RotationRequired: d.w.srv.RotationRequired()}
	for ep := uint32(1); ep <= set.Epoch; ep++ {
		k, err := crypto.OpenVaultKey(d.kp, d.sealed[ep-1])
		if err != nil {
			return set, err
		}
		set.Keys[ep] = k
	}
	return set, nil
}

// rotate is a member (an editor's device) rotating the vault key: a new key sealed to every device, then the
// server's epoch moves. Devices that have not heard find out from a refused upload or an unreadable chunk.
func (w *world) rotate() {
	d := w.devs[w.krng.IntN(len(w.devs))]
	if d.offline {
		return
	}
	w.doRotate(d)
}

// memberLeaves models a member being removed or leaving: they keep the keys of every epoch so far, and the
// server then refuses uploads until some device rotates (which the engines do by themselves on the refusal).
func (w *world) memberLeaves() {
	w.faults["members left"]++
	w.note("USER a member leaves the vault at epoch %d", len(w.keys))
	w.srv.MemberLeft(slices.Clone(w.keys))
}

// rotateIfRequired is a device's Rotate hook: it rotates when a departure owes one and does nothing otherwise.
func (d *device) rotateIfRequired(_ context.Context) error {
	if d.offline && !d.api.calm {
		return errUnavailable
	}
	if d.w.srv.RotationRequired() {
		d.w.doRotate(d)
	}
	return nil
}

func (w *world) doRotate(d *device) {
	k := w.newKey()
	for _, o := range w.devs {
		if err := o.seal(k); err != nil {
			panic(err)
		}
	}
	w.keys = append(w.keys, k)
	w.srv.RotateVault(k)
	w.faults["key rotations"]++
	w.note("USER %s rotates the vault key to epoch %d", d.name, len(w.keys))
}

func (w *world) result(ops int) Result {
	r := Result{Seed: w.seed, Devices: len(w.devs), Ops: ops, Faults: w.faults, Vault: w.keys != nil}
	copy(r.Trace[:], w.traceH.Sum(nil))
	return r
}

func (w *world) note(format string, args ...any) { _, _ = fmt.Fprintf(w.trace, format+"\n", args...) }

func (d *device) now() time.Time { return time.Now().Add(d.skew) }

// Now and After make the device a syncengine.Clock: bubble time plus this device's skew.
func (d *device) Now() time.Time                         { return d.now() }
func (d *device) After(t time.Duration) <-chan time.Time { return time.After(t) }

// boot starts (or, after a crash, restarts) the engine on the device's surviving disk and state database.
func (d *device) boot() error {
	cfg := syncengine.Config{Root: root, StateDir: "/state", DeviceID: d.name, DeviceName: d.name}
	if d.sealed != nil {
		set, err := d.keyset(d.w.ctx)
		if err != nil { // offline at boot: the keys on disk (here, the world's copy) are as of the last epoch the device knew
			set = syncengine.VaultKeyset{Epoch: 1, Keys: map[uint32]crypto.Key{1: d.w.keys[0]}}
		}
		cfg.Vault = syncengine.NewVault(memserver.Namespace, set, d.keyset)
		cfg.Vault.Rotate = d.rotateIfRequired
	}
	e, err := syncengine.New(cfg,
		syncengine.Deps{FS: d.fs, Clock: d, API: d.api, Store: d.db, Logger: d.logger()})
	if err != nil {
		return err
	}
	d.e = e
	return nil
}

// logger discards the engine's log, or sends it to Debug, tagged with the device.
func (d *device) logger() *slog.Logger {
	if Debug == nil {
		return slog.New(slog.DiscardHandler)
	}
	return slog.New(slog.NewTextHandler(Debug, &slog.HandlerOptions{Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}})).With("dev", d.name)
}

// --- random user actions ---

var (
	dirs  = []string{"", "a", "b", "a/c", "B"}
	files = []string{"x.txt", "y.txt", "X.TXT", "big.bin", "notes.md"}
)

func (w *world) pick(xs []string) string { return xs[w.rng.IntN(len(xs))] }

func (w *world) randPath() string {
	return strings.TrimPrefix(path.Join(w.pick(dirs), w.pick(files)), "/")
}

func (w *world) op() {
	if w.keys != nil && w.krng.IntN(100) < 4 { // keys stream: rotating does not shift the devices' random choices
		w.rotate()
	}
	if w.keys != nil && w.krng.IntN(100) < 3 {
		w.memberLeaves()
	}
	d := w.devs[w.rng.IntN(len(w.devs))]
	switch r := w.rng.IntN(100); {
	case r < 40:
		d.write(w.randPath())
	case r < 52:
		d.rename(w.existing(d), w.randPath())
	case r < 55:
		d.rename(w.existingDir(d), w.pick(dirs[1:])+"-moved")
	case r < 61: // a folder into another folder: the case that can make cycles
		from := w.existingDir(d)
		d.rename(from, path.Join(w.existingDir(d), path.Base(from)))
	case r < 72:
		d.remove(w.existing(d))
	case r < 76:
		d.remove(w.existingDir(d))
	case r < 82:
		d.offline = !d.offline
		w.note("USER %s offline=%v", d.name, d.offline)
		w.faults["offline toggles"]++
	case r < 86:
		w.faults["crashes"]++
		w.note("USER %s crash", d.name)
		d.e.Close()
		_ = d.boot()
	case r < 90:
		d.fs.full = !d.fs.full
		w.faults["disk full toggles"]++
	case r < 95:
		if d.e.Status().State == "paused" {
			d.e.Resume()
		} else {
			d.e.Pause()
		}
	default:
		time.Sleep(time.Duration(w.rng.IntN(120)) * time.Second) // a quiet spell
	}
}

// existing picks a file on the device's disk, or "" when there is none.
func (w *world) existing(d *device) string {
	var out []string
	for p, isDir := range d.tree() {
		if !isDir {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return ""
	}
	slices.Sort(out)
	return w.pick(out)
}

func (w *world) existingDir(d *device) string {
	var out []string
	for p, isDir := range d.tree() {
		if isDir {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return ""
	}
	slices.Sort(out)
	return w.pick(out)
}

// notify tells the engine about a path, as the watcher would, unless the watcher misses it.
func (d *device) notify(p string) {
	if d.w.rng.Float64() < pMissEvent {
		d.w.faults["missed watcher events"]++
		return
	}
	d.e.NotifyLocal(p)
}

func (d *device) content(p string) []byte {
	d.w.writes++
	head := fmt.Sprintf("%s wrote %s (#%d, seed %d)\n", d.name, p, d.w.writes, d.w.seed)
	if strings.HasSuffix(p, ".bin") && d.w.rng.IntN(4) == 0 { // a multi-chunk file now and then
		big := chunker.GoldenInput(d.w.rng.Uint64(), 300<<10+d.w.rng.IntN(500<<10))
		return append([]byte(head), big...)
	}
	return []byte(head + strings.Repeat("~", d.w.rng.IntN(200)))
}

func (d *device) write(p string) {
	if d.fs.full {
		return // the editor fails to save; nothing new to keep
	}
	abs := path.Join(root, p)
	if st, err := d.fs.Stat(abs); err == nil && st.IsDir() {
		return
	}
	var made []string
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		st, err := d.fs.Stat(path.Join(root, dir))
		if err == nil && !st.IsDir() {
			return // a file is where the folder should be
		}
		if err != nil {
			made = append(made, dir)
		}
	}
	if err := d.fs.MkdirAll(path.Dir(abs)); err != nil {
		return
	}
	data := d.content(p)
	d.drop(p)
	f, err := d.fs.Create(abs)
	if err != nil {
		return
	}
	_, _ = f.Write(data)
	_ = f.Close()
	h := d.w.contentID(data)
	d.mine[h] = true
	d.w.pending[h]++
	d.w.note("USER %s write %s %s", d.name, p, h[:8])
	slices.Reverse(made)
	for _, m := range made {
		d.notify(m)
	}
	d.notify(p)
}

func (d *device) rename(from, to string) {
	if from == "" || from == to || strings.HasPrefix(to+"/", from+"/") {
		return
	}
	if _, err := d.fs.Stat(path.Join(root, to)); err == nil {
		return
	}
	if st, err := d.fs.Stat(path.Join(root, path.Dir(to))); path.Dir(to) != "." && (err != nil || !st.IsDir()) {
		return
	}
	if err := d.fs.Rename(path.Join(root, from), path.Join(root, to)); err != nil {
		return
	}
	d.w.note("USER %s rename %s -> %s", d.name, from, to)
	if d.w.rng.IntN(2) == 0 {
		d.notify(from)
		d.notify(to)
	} else {
		d.notify(to)
		d.notify(from)
	}
}

func (d *device) remove(p string) {
	if p == "" {
		return
	}
	var gone []string
	for q := range d.tree() {
		if q == p || strings.HasPrefix(q, p+"/") {
			gone = append(gone, q)
		}
	}
	d.w.note("USER %s remove %s", d.name, p)
	sort.Sort(sort.Reverse(sort.StringSlice(gone))) // children first
	for _, q := range gone {
		d.drop(q)
		_ = d.fs.Remove(path.Join(root, q))
	}
	for _, q := range gone {
		d.notify(q)
	}
}

// drop notes that the user is about to overwrite or delete the file at p: if it holds content this
// device wrote, that content no longer has to survive. Content is unique per write, so the hash identifies
// it wherever the engine has moved it.
func (d *device) drop(p string) {
	b := d.read(p)
	if b == nil {
		return
	}
	h := d.w.contentID(b)
	if !d.mine[h] {
		return
	}
	delete(d.mine, h)
	if d.w.pending[h]--; d.w.pending[h] <= 0 {
		delete(d.w.pending, h)
	}
}

// contentID identifies a written content (unique per write) whatever key it is uploaded under, and remembers its bytes.
func (w *world) contentID(b []byte) string {
	id := fmt.Sprintf("%x", sha256.Sum256(b))
	w.written[id] = b
	return id
}

// serverHashes is what the server may record for a file's bytes: the hash of its chunk IDs, which in a vault are
// keyed with the vault key of the epoch it was uploaded under, so any epoch's key can be the right one.
func (w *world) serverHashes(b []byte) []string {
	cs := chunker.Split(b)
	if w.keys == nil {
		return []string{chunker.ContentHash(cs).String()}
	}
	var out []string
	for _, k := range w.keys {
		for i := range cs {
			cs[i].Hash = crypto.ChunkID(k, b[cs[i].Offset:cs[i].Offset+int64(cs[i].Length)])
		}
		out = append(out, chunker.ContentHash(cs).String())
	}
	return out
}

// tree lists the device's sync folder: path -> is a folder.
func (d *device) tree() map[string]bool {
	out := map[string]bool{}
	var walk func(dir string)
	walk = func(dir string) {
		des, _ := d.fs.ReadDir(path.Join(root, dir))
		for _, de := range des {
			p := strings.TrimPrefix(path.Join(dir, de.Name()), "/")
			if p == ".syncvault" {
				continue
			}
			out[p] = de.IsDir()
			if de.IsDir() {
				walk(p)
			}
		}
	}
	walk("")
	return out
}

func (d *device) read(p string) []byte {
	f, err := d.fs.Open(path.Join(root, p))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	b, _ := io.ReadAll(f)
	return b
}

// --- the end of a run ---

// quiesce brings every device online with no faults and steps them until nothing is left to do.
func (w *world) quiesce() error {
	for _, d := range w.devs {
		d.offline, d.fs.full = false, false
		d.e.Resume()
	}
	for _, d := range w.devs {
		d.api.calm = true
	}
	// The 6-hourly Merkle resync is the safety net for any bug in incremental sync: run it until a whole cycle
	// changes nothing (at most 4 cycles).
	prev := ""
	for range 4 {
		time.Sleep(syncengine.MerkleInterval + time.Second) // every device rescans its disk and runs a Merkle resync
		if err := w.untilQuiet(); err != nil {
			return err
		}
		snap := w.snapshot()
		if snap == prev {
			return nil
		}
		prev = snap
	}
	return errors.New("the Merkle resync keeps finding changes")
}

// untilQuiet steps every device until nothing changes. Quiet means
// three rounds, a minute apart (past retry backoffs, held-back deletes and the 60 s poll), in which nothing
// changed on the server or any disk and no step failed.
func (w *world) untilQuiet() error {
	last, idle := "", 0
	for range 400 {
		failed := false
		for _, d := range w.devs {
			d.e.NotifyRemote(w.srv.Seq())
			for range 1000 {
				p, err := d.e.Step(w.ctx)
				if err != nil {
					failed = true
					w.note("quiesce step %s: %v", d.name, err)
				}
				if !p {
					break
				}
			}
		}
		snap := w.snapshot()
		if snap == last && !failed {
			if idle++; idle == 3 {
				return nil
			}
		} else {
			idle = 0
		}
		last = snap
		time.Sleep(time.Minute)
	}
	return errors.New("devices did not go quiet")
}

// snapshot summarises the server's change log and every device's disk and queue.
func (w *world) snapshot() string {
	h := sha256.New()
	_, _ = fmt.Fprintln(h, w.srv.Seq())
	for _, d := range w.devs {
		t := d.tree()
		ps := make([]string, 0, len(t))
		for p := range t {
			ps = append(ps, p)
		}
		slices.Sort(ps)
		for _, p := range ps {
			_, _ = fmt.Fprintln(h, d.name, p, sha256.Sum256(d.read(p)))
		}
		_, _ = fmt.Fprintln(h, d.e.Status().Queue)
	}
	return string(h.Sum(nil))
}

// check verifies the invariants.
func (w *world) check() error {
	// S4: the server's tree has no cycle, orphan or deleted parent, and every device's synced state forms a tree
	// that matches its disk (a state entry whose folder is missing would be an orphan).
	if err := w.srv.CheckTree(); err != nil {
		return fmt.Errorf("server tree: %w", err)
	}
	for _, d := range w.devs {
		if err := d.checkState(); err != nil {
			return fmt.Errorf("%s state: %w", d.name, err)
		}
	}
	srv := w.srv.Tree()
	for _, d := range w.devs {
		local := d.tree()
		var diffs []string
		for p, isDir := range local {
			it, ok := srv[p]
			switch {
			case !ok:
				diffs = append(diffs, "only on device: "+p)
			case isDir != (it.Hash == ""):
				diffs = append(diffs, "type differs: "+p)
			case !isDir && !slices.Contains(w.serverHashes(d.read(p)), it.Hash):
				diffs = append(diffs, "content differs: "+p)
			}
		}
		for p := range srv {
			if _, ok := local[p]; !ok {
				diffs = append(diffs, "only on server: "+p)
			}
		}
		if len(diffs) > 0 && Debug != nil {
			all, _ := d.db.All()
			for _, x := range all {
				_, _ = fmt.Fprintln(Debug, "STATE", d.name, x.Path, "id="+x.FileID, x.Version, x.IsDir)
			}
			for p, it := range srv {
				_, _ = fmt.Fprintln(Debug, "SERVER", p, "id="+it.ID)
			}
		}
		if len(diffs) > 0 {
			slices.Sort(diffs)
			return fmt.Errorf("%s differs from the server: %s", d.name, strings.Join(diffs, "; "))
		}
	}
	if err := w.srv.CheckRefs(); err != nil {
		return err
	}
	if w.keys != nil {
		// Every file's content starts with "<device> wrote "; none of it may be readable in what the server stores.
		if v := w.srv.Violations(); len(v) > 0 {
			return fmt.Errorf("vault rules broken: %v", v)
		}
		if leaked := w.srv.BlobsContaining([]byte(" wrote ")); len(leaked) > 0 {
			return fmt.Errorf("plaintext found in stored chunks %v", leaked)
		}
	}
	stored := w.srv.Contents()
	var lost []string
	for id := range w.pending {
		found := false
		for _, h := range w.serverHashes(w.written[id]) {
			found = found || stored[h]
		}
		if !found {
			lost = append(lost, id)
		}
	}
	if len(lost) > 0 {
		return fmt.Errorf("%d written contents exist neither as a file nor as a version: %v", len(lost), lost)
	}
	return nil
}

// --- faults ---

var errUnavailable = connect.NewError(connect.CodeUnavailable, errors.New("sim: network fault"))

// faulty is a device's connection: it drops requests and responses, and fails chunk transfers, as the seed
// says. Non-chunk calls come only from the device's Step, so they draw from the world's generator in order;
// chunk transfers run in parallel, so their faults come from a hash of (seed, device, URL, attempt).
type faulty struct {
	*memserver.API
	d     *device
	calm  bool // quiesce: no more faults
	mu    sync.Mutex
	tries map[string]int
}

func (f *faulty) fail(p float64) bool {
	return !f.calm && f.d.w.rng.Float64() < p
}

func call[T any](f *faulty, op string, fn func() (T, error)) (T, error) {
	var zero T
	w := f.d.w
	if f.d.offline && !f.calm {
		w.note("%s %s offline", f.d.name, op)
		return zero, errUnavailable
	}
	if f.fail(pDropRequest) {
		w.faults["dropped requests"]++
		w.note("%s %s dropped", f.d.name, op)
		return zero, errUnavailable
	}
	out, err := fn()
	w.note("%s %s -> %v", f.d.name, op, connect.CodeOf(err))
	if err == nil && f.fail(pDropResponse) {
		w.faults["lost responses"]++
		return zero, errUnavailable
	}
	return out, err
}

func done(err error) (struct{}, error) { return struct{}{}, err }

func (f *faulty) ListFolder(ctx context.Context, id string) ([]*v1.FileInfo, error) {
	return call(f, "ListFolder "+id, func() ([]*v1.FileInfo, error) { return f.API.ListFolder(ctx, id) })
}

func (f *faulty) Stat(ctx context.Context, id string) (*v1.FileInfo, error) {
	return call(f, "Stat "+id, func() (*v1.FileInfo, error) { return f.API.Stat(ctx, id) })
}

func (f *faulty) CreateFolder(ctx context.Context, parent, name string) (*v1.FileInfo, error) {
	return call(f, "CreateFolder "+parent+"/"+name, func() (*v1.FileInfo, error) { return f.API.CreateFolder(ctx, parent, name) })
}

func (f *faulty) Delete(ctx context.Context, id string) error {
	_, err := call(f, "Delete "+id, func() (struct{}, error) { return done(f.API.Delete(ctx, id)) })
	return err
}

func (f *faulty) Move(ctx context.Context, id, parent, name string) (*v1.FileInfo, error) {
	return call(f, "Move "+id+" "+parent+"/"+name, func() (*v1.FileInfo, error) { return f.API.Move(ctx, id, parent, name) })
}

func (f *faulty) GetDownloadPlan(ctx context.Context, id string) (*v1.GetDownloadPlanResponse, error) {
	return call(f, "GetDownloadPlan "+id, func() (*v1.GetDownloadPlanResponse, error) { return f.API.GetDownloadPlan(ctx, id) })
}

func (f *faulty) StartUpload(ctx context.Context, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error) {
	return call(f, "StartUpload "+m.GetFileId()+" "+m.GetParentId()+"/"+m.GetName(), func() (*v1.StartUploadResponse, error) {
		return f.API.StartUpload(ctx, m)
	})
}

func (f *faulty) GetUploadSession(ctx context.Context, id string) (*v1.GetUploadSessionResponse, error) {
	return call(f, "GetUploadSession "+id, func() (*v1.GetUploadSessionResponse, error) { return f.API.GetUploadSession(ctx, id) })
}

func (f *faulty) CommitUpload(ctx context.Context, id string) (*v1.CommitUploadResponse, error) {
	return call(f, "CommitUpload "+id, func() (*v1.CommitUploadResponse, error) { return f.API.CommitUpload(ctx, id) })
}

func (f *faulty) ListChanges(ctx context.Context, since int64) (*v1.ListChangesResponse, error) {
	return call(f, fmt.Sprint("ListChanges ", since), func() (*v1.ListChangesResponse, error) { return f.API.ListChanges(ctx, since) })
}

func (f *faulty) GetTreeHash(ctx context.Context, id string) (*v1.GetTreeHashResponse, error) {
	return call(f, "GetTreeHash "+id, func() (*v1.GetTreeHashResponse, error) { return f.API.GetTreeHash(ctx, id) })
}

// blobFault decides a chunk transfer's fate from its identity alone, so parallel transfers stay replayable.
func (f *faulty) blobFault(url string) bool {
	if f.calm || f.d.offline {
		return f.d.offline && !f.calm
	}
	f.mu.Lock()
	f.tries[url]++
	n := f.tries[url]
	f.mu.Unlock()
	h := fnv.New64a()
	_ = binary.Write(h, binary.LittleEndian, f.d.w.seed)
	_, _ = fmt.Fprintf(h, "%s %s %d", f.d.name, url, n)
	return float64(h.Sum64()%10000)/10000 < pBlobFail
}

func (f *faulty) PutBlob(ctx context.Context, url string, headers map[string]string, body []byte) error {
	if f.blobFault("put " + url) {
		return errUnavailable
	}
	return f.API.PutBlob(ctx, url, headers, body)
}

func (f *faulty) GetBlob(ctx context.Context, url string) ([]byte, error) {
	if f.blobFault("get " + url) {
		return nil, errUnavailable // a crash mid-download looks the same to the engine: a partial temp file
	}
	return f.API.GetBlob(ctx, url)
}

// diskFS is the device's disk; while full, creating and writing files fails with ENOSPC.
type diskFS struct {
	*syncengine.MemFS
	full bool
}

func (d *diskFS) Create(n string) (syncengine.File, error) {
	if d.full {
		return nil, &fs.PathError{Op: "create", Path: n, Err: syscall.ENOSPC}
	}
	return d.MemFS.Create(n)
}

// checkState verifies the engine's synced-state table: every entry's folder is a synced folder, the entry
// exists on disk, and no file id appears twice, so the device's tree has no orphan and no duplicate.
func (d *device) checkState() error {
	all, err := d.db.All()
	if err != nil {
		return err
	}
	dirs, ids := map[string]bool{"": true}, map[string]string{}
	for _, x := range all {
		if x.IsDir {
			dirs[x.Path] = true
		}
		if other, dup := ids[x.FileID]; dup {
			return fmt.Errorf("file id %s is at both %s and %s", x.FileID, other, x.Path)
		}
		ids[x.FileID] = x.Path
	}
	local := d.tree()
	for _, x := range all {
		if p := strings.TrimPrefix(path.Dir(x.Path), "."); !dirs[strings.TrimPrefix(p, "/")] {
			return fmt.Errorf("%s has no synced folder %q (orphan)", x.Path, p)
		}
		if _, ok := local[x.Path]; !ok {
			return fmt.Errorf("%s is synced but missing on disk", x.Path)
		}
	}
	return nil
}
