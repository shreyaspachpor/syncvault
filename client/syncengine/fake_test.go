package syncengine

import (
	"context"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shreyaspachpor/syncvault/client/syncengine/memserver"

	"github.com/shreyaspachpor/syncvault/client/localdb"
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
	*memserver.API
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
	return c.API.StartUpload(ctx, m)
}

func (c *countingAPI) GetDownloadPlan(ctx context.Context, id string) (*v1.GetDownloadPlanResponse, error) {
	c.note("GetDownloadPlan " + id)
	return c.API.GetDownloadPlan(ctx, id)
}

func (c *countingAPI) Delete(ctx context.Context, id string) error {
	c.note("Delete " + id)
	return c.API.Delete(ctx, id)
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

func newDevice(t *testing.T, s *world, name string) *device {
	t.Helper()
	db, err := localdb.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mfs := NewMemFS(s.clock.Now)
	a := &countingAPI{API: s.API(name)}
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
func settle(t *testing.T, s *world, ds ...*device) {
	t.Helper()
	waited := false
	for range 1000 {
		moved := false
		for _, d := range ds {
			d.e.NotifyRemote(s.Seq())
			p, err := d.e.Step(t.Context())
			if err != nil {
				t.Fatalf("%s: step: %v", d.e.cfg.DeviceID, err)
			}
			moved = moved || p
		}
		if !moved {
			if waited {
				return
			}
			s.clock.Advance(MoveWindow) // let held-back deletes come due
			waited = true
			continue
		}
		waited = false
	}
	t.Fatal("did not settle")
}

// world is the shared server and the clock every device reads.
type world struct {
	*memserver.Server
	clock *fakeClock
}

func (c *countingAPI) Move(ctx context.Context, id, parentID, name string) (*v1.FileInfo, error) {
	c.note("Move " + name)
	return c.API.Move(ctx, id, parentID, name)
}

// rename renames on disk and tells the engine about both paths, in the given order.
func (d *device) rename(from, to string, createFirst bool) {
	d.t.Helper()
	_ = d.fs.MkdirAll(path.Join("/sync", path.Dir(to)))
	if err := d.fs.Rename(path.Join("/sync", from), path.Join("/sync", to)); err != nil {
		d.t.Fatal(err)
	}
	if createFirst {
		d.e.NotifyLocal(to)
		d.e.NotifyLocal(from)
	} else {
		d.e.NotifyLocal(from)
		d.e.NotifyLocal(to)
	}
}

func (d *device) remove(rel string) {
	d.t.Helper()
	if err := d.fs.Remove(path.Join("/sync", rel)); err != nil {
		d.t.Fatal(err)
	}
	d.e.NotifyLocal(rel)
}

func converged(t *testing.T, ds ...*device) []string {
	t.Helper()
	want := ds[0].tree()
	for _, d := range ds[1:] {
		if got := d.tree(); !slices.Equal(got, want) {
			t.Fatalf("not converged:\n%s %v\n%s %v", ds[0].e.cfg.DeviceID, want, d.e.cfg.DeviceID, got)
		}
	}
	return want
}
