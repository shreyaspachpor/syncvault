// Package integration runs two sync engines against a real server (built from ./server and run as a
// subprocess, since server/internal is not importable from the client module) backed by Postgres, Valkey
// and SeaweedFS in testcontainers.
package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/localdb"
	"github.com/shreyaspachpor/syncvault/client/syncengine"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
)

var serverURL string

func TestMain(m *testing.M) { os.Exit(testMain(m)) }

func testMain(m *testing.M) int {
	if os.Getenv("CI") != "" && runtime.GOOS != "linux" {
		fmt.Println("skipping: CI's Windows and macOS runners cannot run the Linux containers this test needs")
		return 0
	}
	ctx := context.Background()
	fail := func(what string, err error) int { fmt.Fprintf(os.Stderr, "%s: %v\n", what, err); return 1 }
	pg, err := postgres.Run(ctx, "postgres:18", postgres.WithDatabase("sv"), postgres.WithUsername("sv"),
		postgres.WithPassword("sv"), postgres.BasicWaitStrategies())
	if err != nil {
		return fail("start postgres", err)
	}
	defer func() { _ = testcontainers.TerminateContainer(pg) }()
	vc, err := testcontainers.Run(ctx, "valkey/valkey:9-alpine", testcontainers.WithExposedPorts("6379/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("6379/tcp")))
	if err != nil {
		return fail("start valkey", err)
	}
	defer func() { _ = testcontainers.TerminateContainer(vc) }()
	repo, err := filepath.Abs("../..")
	if err != nil {
		return fail("repo root", err)
	}
	sw, err := testcontainers.Run(ctx, "chrislusf/seaweedfs:4.56",
		testcontainers.WithCmd("server", "-dir=/data", "-ip.bind=0.0.0.0", "-s3", "-s3.config=/etc/seaweedfs/s3.json"),
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: filepath.Join(repo, "deploy", "seaweedfs", "s3.json"),
			ContainerFilePath: "/etc/seaweedfs/s3.json", FileMode: 0o644}),
		testcontainers.WithExposedPorts("8333/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/healthz").WithPort("8333/tcp").WithStartupTimeout(2*time.Minute)))
	if err != nil {
		return fail("start seaweedfs", err)
	}
	defer func() { _ = testcontainers.TerminateContainer(sw) }()
	s3url, err := sw.PortEndpoint(ctx, "8333/tcp", "http")
	if err != nil {
		return fail("seaweedfs endpoint", err)
	}
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return fail("dsn", err)
	}
	vaddr, err := vc.Endpoint(ctx, "")
	if err != nil {
		return fail("valkey endpoint", err)
	}

	tmp, err := os.MkdirTemp("", "sv-client-it")
	if err != nil {
		return fail("temp dir", err)
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "server")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "./server/cmd/server") //nolint:gosec // builds this repo's server
	build.Dir, build.Stdout, build.Stderr = repo, os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		return fail("build server", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail("free port", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	srv := exec.Command(bin) //nolint:gosec // the binary built above
	srv.Env = append(os.Environ(),
		"SYNCVAULT_HTTP_ADDR="+addr, "DATABASE_URL="+dsn, "VALKEY_ADDR="+vaddr,
		"S3_ENDPOINT="+s3url, "S3_PUBLIC_ENDPOINT="+s3url, "S3_REGION=us-east-1",
		"S3_ACCESS_KEY=syncvault-dev", "S3_SECRET_KEY=syncvault-dev-secret", "S3_BUCKET=syncvault-chunks",
		"JWT_SECRET="+strings.Repeat("i", 32), "WEB_ORIGIN=http://localhost:5173", "LOGIN_RATE_LIMIT_PER_MINUTE=1000")
	var logs bytes.Buffer
	srv.Stdout, srv.Stderr = &logs, &logs
	if err := srv.Start(); err != nil {
		return fail("start server", err)
	}
	defer func() { _ = srv.Process.Kill(); _ = srv.Wait() }()
	serverURL = "http://" + addr
	for i := 0; ; i++ {
		if res, err := http.Get(serverURL + "/healthz"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		if i == 300 {
			fmt.Fprintln(os.Stderr, logs.String())
			return fail("server health", fmt.Errorf("not healthy after 30 s"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	code := m.Run()
	if code != 0 {
		fmt.Fprintln(os.Stderr, "server log:\n"+logs.String())
	}
	return code
}

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }

// countingAPI counts the chunk bytes a device PUTs.
type countingAPI struct {
	*api.Client
	putBytes atomic.Int64
}

func (c *countingAPI) PutBlob(ctx context.Context, url string, h map[string]string, body []byte) error {
	c.putBytes.Add(int64(len(body)))
	return c.Client.PutBlob(ctx, url, h, body)
}

type node struct {
	name, root, state string
	cfg               syncengine.Config
	api               *countingAPI
	e                 *syncengine.Engine
	cancel            context.CancelFunc
	done              chan struct{}
	logs              lockedBuffer
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) tail(n int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := strings.Split(l.b.String(), "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}

func (n *node) start(t *testing.T) {
	t.Helper()
	log := slog.New(slog.NewJSONHandler(&n.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e, err := syncengine.New(n.cfg, syncengine.Deps{API: n.api, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.e, n.cancel, n.done = e, cancel, make(chan struct{})
	go func() {
		defer close(n.done)
		if err := e.Run(ctx); err != nil {
			t.Errorf("%s: run: %v", n.name, err)
		}
	}()
}

func (n *node) stop() {
	n.cancel()
	<-n.done
}

func (n *node) path(rel string) string { return filepath.Join(n.root, filepath.FromSlash(rel)) }

// tree is every file and folder under the root (without .syncvault) as path=sha-ish content summary.
func (n *node) tree() []string {
	var out []string
	_ = filepath.WalkDir(n.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == n.root {
			return nil
		}
		rel, _ := filepath.Rel(n.root, p)
		rel = filepath.ToSlash(rel)
		if d.Name() == ".syncvault" { // the engine's own folder, at the root and in each shared folder
			return filepath.SkipDir
		}
		if d.IsDir() {
			out = append(out, rel+"/")
			return nil
		}
		b, _ := os.ReadFile(p) //nolint:gosec // test temp dir
		if len(b) > 64 {
			b = fmt.Appendf(nil, "%d bytes %x", len(b), b[len(b)/2:len(b)/2+8])
		}
		out = append(out, rel+"="+string(b))
		return nil
	})
	return out
}

func newNode(t *testing.T, name, token, deviceID string) *node {
	dir := t.TempDir()
	n := &node{name: name, root: filepath.Join(dir, "root"), state: filepath.Join(dir, "state")}
	n.cfg = syncengine.Config{Root: n.root, StateDir: n.state, DeviceID: deviceID, ServerURL: serverURL, DeviceName: name}
	n.api = &countingAPI{Client: api.New(serverURL, staticToken(token))}
	return n
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for !cond() {
		if time.Since(start) > timeout {
			t.Fatalf("timed out after %v waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return time.Since(start)
}

func fileIs(path string, want []byte) func() bool {
	return func() bool {
		b, err := os.ReadFile(path) //nolint:gosec // test temp dir
		return err == nil && bytes.Equal(b, want)
	}
}

func idle(n *node) func() bool {
	return func() bool { s := n.e.Status(); return s.State == "synced" && s.Queue == 0 }
}

func converged(a, b *node) func() bool {
	return func() bool { return slices.Equal(a.tree(), b.tree()) }
}

func TestTwoDevices(t *testing.T) {
	ctx := t.Context()
	authc := syncvaultv1connect.NewAuthServiceClient(http.DefaultClient, serverURL)
	email := fmt.Sprintf("it-%d@example.com", time.Now().UnixNano())
	reg, err := authc.Register(ctx, connect.NewRequest(&v1.RegisterRequest{Email: email, Password: "correct horse battery",
		DisplayName: "IT", Device: &v1.DeviceInfo{Name: "A", Platform: "windows", ClientVersion: "it"}}))
	if err != nil {
		t.Fatal(err)
	}
	lg, err := authc.Login(ctx, connect.NewRequest(&v1.LoginRequest{Email: email, Password: "correct horse battery",
		Device: &v1.DeviceInfo{Name: "B", Platform: "windows", ClientVersion: "it"}}))
	if err != nil {
		t.Fatal(err)
	}
	sa, sb := reg.Msg.GetSession(), lg.Msg.GetSession()
	a := newNode(t, "A", sa.GetAccessToken(), sa.GetDeviceId())
	b := newNode(t, "B", sb.GetAccessToken(), sb.GetDeviceId())
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A status %+v\nA log tail:\n%s", a.e.Status(), a.logs.tail(40))
			t.Logf("B status %+v\nB log tail:\n%s", b.e.Status(), b.logs.tail(40))
		}
	})
	a.start(t)
	b.start(t)
	defer a.stop()
	defer func() { b.stop() }()
	waitFor(t, 15*time.Second, "both engines idle", func() bool { return idle(a)() && idle(b)() })

	t.Run("new file in A appears in B within 5 s", func(t *testing.T) {
		// The first write is not timed against the limit: SeaweedFS allocates its first volume lazily (seconds).
		if err := os.WriteFile(a.path("warm-up.txt"), []byte("warm"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("first file ever (includes SeaweedFS volume allocation): %v",
			waitFor(t, 20*time.Second, "warm-up in B", fileIs(b.path("warm-up.txt"), []byte("warm"))))
		var lat []time.Duration
		for i := range 3 {
			body := fmt.Appendf(nil, "hello %d at %v", i, time.Now())
			rel := fmt.Sprintf("hello-%d.txt", i)
			if err := os.WriteFile(a.path(rel), body, 0o600); err != nil {
				t.Fatal(err)
			}
			d := waitFor(t, 10*time.Second, rel+" in B", fileIs(b.path(rel), body))
			lat = append(lat, d)
		}
		t.Logf("CP6 demo latency (write in A -> file complete in B): %v", lat)
		if slices.Max(lat) > 5*time.Second {
			t.Fatalf("latency %v over 5 s", lat)
		}
	})

	t.Run("edit in B propagates to A", func(t *testing.T) {
		body := []byte("edited in B")
		if err := os.WriteFile(b.path("hello-0.txt"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		d := waitFor(t, 10*time.Second, "edit in A", fileIs(a.path("hello-0.txt"), body))
		t.Logf("edit latency B -> A: %v", d)
	})

	t.Run("folder create and delete", func(t *testing.T) {
		if err := os.MkdirAll(a.path("photos/2026"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.path("photos/2026/cat.txt"), []byte("meow"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(a.path("empty"), 0o750); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "folders in B", func() bool {
			_, err := os.Stat(b.path("empty"))
			return err == nil && fileIs(b.path("photos/2026/cat.txt"), []byte("meow"))()
		})
		if err := os.RemoveAll(a.path("photos")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(a.path("empty")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "folder deletes in B", func() bool {
			_, e1 := os.Stat(b.path("photos"))
			_, e2 := os.Stat(b.path("empty"))
			return os.IsNotExist(e1) && os.IsNotExist(e2)
		})
	})

	t.Run("20 MiB delta edit uploads only changed chunks", func(t *testing.T) {
		data := make([]byte, 20<<20)
		_, _ = rand.Read(data)
		if err := os.WriteFile(a.path("big.bin"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		d := waitFor(t, 60*time.Second, "big.bin in B", fileIs(b.path("big.bin"), data))
		waitFor(t, 10*time.Second, "A idle", idle(a))
		full := a.api.putBytes.Load()
		t.Logf("20 MiB initial sync: %v, %d bytes PUT", d, full)

		a.api.putBytes.Store(0)
		copy(data[10<<20:], "a small edit in the middle")
		if err := os.WriteFile(a.path("big.bin"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		d = waitFor(t, 60*time.Second, "edited big.bin in B", fileIs(b.path("big.bin"), data))
		waitFor(t, 10*time.Second, "A idle", idle(a))
		delta := a.api.putBytes.Load()
		t.Logf("delta edit: %v, %d bytes PUT (%.1f%% of the file)", d, delta, float64(delta)*100/float64(len(data)))
		if delta == 0 || delta > 3*4<<20 {
			t.Fatalf("delta edit PUT %d bytes", delta)
		}
	})

	t.Run("restart of B resumes from its cursor", func(t *testing.T) {
		b.stop()
		db, err := localdb.Open(filepath.Join(b.state, "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		cursor, err := db.Cursor("")
		_ = db.Close()
		if err != nil || cursor == 0 {
			t.Fatalf("B's cursor = %d, %v", cursor, err)
		}
		body := []byte("written while B was down")
		if err := os.WriteFile(a.path("while-down.txt"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "A idle", func() bool {
			r := a.e.Status().Recent
			return len(r) > 0 && r[0].Path == "while-down.txt" && idle(a)()
		})
		b.start(t)
		d := waitFor(t, 15*time.Second, "B catches up", fileIs(b.path("while-down.txt"), body))
		t.Logf("B restarted from cursor %d and caught up in %v", cursor, d)
		waitFor(t, 15*time.Second, "trees converge", converged(a, b))
	})

	t.Run("bandwidth limit slows transfers and lifts without restart", func(t *testing.T) {
		waitFor(t, 15*time.Second, "both engines idle", func() bool { return idle(a)() && idle(b)() })
		a.api.SetBandwidth(256) // KiB/s up from A; B downloads at the same limit
		b.api.SetBandwidth(256)
		body := make([]byte, 1<<20)
		_, _ = rand.Read(body)
		start := time.Now()
		if err := os.WriteFile(a.path("limited.bin"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 60*time.Second, "limited file in B", fileIs(b.path("limited.bin"), body))
		// 1 MiB (plus encoding overhead) at 256 KiB/s is about 4 s up, and the same down.
		if d := time.Since(start); d < 3500*time.Millisecond {
			t.Fatalf("limited transfer took %v, want at least 3.5 s", d)
		}
		a.api.SetBandwidth(0)
		b.api.SetBandwidth(0)
		_, _ = rand.Read(body)
		start = time.Now()
		if err := os.WriteFile(a.path("unlimited.bin"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 30*time.Second, "unlimited file in B", fileIs(b.path("unlimited.bin"), body))
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("unlimited transfer took %v", d)
		}
	})
	t.Run("offline edits on both sides make a conflicted copy and converge", func(t *testing.T) {
		if err := os.WriteFile(a.path("plan.txt"), []byte("v1"), 0o600); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "plan.txt in B", fileIs(b.path("plan.txt"), []byte("v1")))
		waitFor(t, 10*time.Second, "both idle", func() bool { return idle(a)() && idle(b)() })
		a.e.Pause()
		b.e.Pause()
		if err := os.WriteFile(a.path("plan.txt"), []byte("A's offline edit"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(b.path("plan.txt"), []byte("B's offline edit"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond) // let both watchers settle the edits while paused
		b.e.Resume()
		waitFor(t, 10*time.Second, "B idle", idle(b))
		a.e.Resume()
		waitFor(t, 20*time.Second, "trees converge", func() bool {
			return converged(a, b)() && len(a.e.Conflicts()) == 1 && len(b.e.Conflicts()) == 1
		})
		tr := a.tree()
		t.Logf("converged tree: %v", tr)
		if !slices.Contains(tr, "plan.txt=B's offline edit") {
			t.Fatalf("plan.txt is not B's version: %v", tr)
		}
		found := false
		for _, p := range tr {
			if strings.HasPrefix(p, "plan (conflicted copy from A ") && strings.HasSuffix(p, ").txt=A's offline edit") {
				found = true
			}
		}
		if !found {
			t.Fatalf("no conflicted copy of A's edit: %v", tr)
		}
	})
}
