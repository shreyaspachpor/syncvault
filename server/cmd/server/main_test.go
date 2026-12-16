package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/config"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
	"github.com/shreyaspachpor/syncvault/server/migrations"
)

// Integration tests: real Postgres 18 and Valkey in containers, the real handler wiring, generated Connect clients.
var (
	pool   *pgxpool.Pool
	vk     *realtime.Valkey
	srv    *httptest.Server
	authc  syncvaultv1connect.AuthServiceClient
	devc   syncvaultv1connect.DeviceServiceClient
	filec  syncvaultv1connect.FileServiceClient
	upc    syncvaultv1connect.UploadServiceClient
	syncc  syncvaultv1connect.SyncServiceClient
	sharec syncvaultv1connect.ShareServiceClient
	linkc  syncvaultv1connect.LinkServiceClient
	acctc  syncvaultv1connect.AccountServiceClient
	keyc   syncvaultv1connect.KeyServiceClient
	// The raw object store, for the test that scans the bucket for plaintext.
	testS3     *s3.Client
	testBucket = "syncvault-chunks"
	// A second server instance sharing Postgres and Valkey, for cross-instance fan-out. Its heartbeat is long, so
	// a stream closing there on revocation proves the Valkey event, not the heartbeat's device check.
	syncB syncvaultv1connect.SyncServiceClient
	// testBlob is the chunk store the handlers use, for GC tests that look at or tamper with objects.
	testBlob storage.Blob
)

func TestMain(m *testing.M) { os.Exit(testMain(m)) }

func testMain(m *testing.M) int {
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

	s3json, err := filepath.Abs("../../../deploy/seaweedfs/s3.json")
	if err != nil {
		return fail("s3.json", err)
	}
	sw, err := testcontainers.Run(ctx, "chrislusf/seaweedfs:4.56",
		testcontainers.WithCmd("server", "-dir=/data", "-ip.bind=0.0.0.0", "-s3", "-s3.config=/etc/seaweedfs/s3.json"),
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: s3json, ContainerFilePath: "/etc/seaweedfs/s3.json", FileMode: 0o644}),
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
	s3c := storage.NewS3(s3url, "us-east-1", "syncvault-dev", "syncvault-dev-secret")
	testS3 = s3c
	blob := storage.NewBlob(s3c, s3c, "syncvault-chunks")
	testBlob = blob
	if err := blob.EnsureBucket(ctx); err != nil {
		return fail("bucket", err)
	}

	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return fail("dsn", err)
	}
	if pool, err = pgxpool.New(ctx, dsn); err != nil {
		return fail("pool", err)
	}
	defer pool.Close()
	if err := migrations.Up(ctx, pool); err != nil {
		return fail("migrate", err)
	}
	addr, err := vc.Endpoint(ctx, "")
	if err != nil {
		return fail("valkey endpoint", err)
	}
	vk = realtime.NewValkey(addr)
	defer vk.Close()

	cfg := config.Config{
		JWTSecret: []byte(strings.Repeat("t", 32)), WebOrigin: "http://localhost:5173", LoginRateLimit: 5,
		WatchHeartbeat: 200 * time.Millisecond,
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := newHandler(slog.New(slog.NewTextHandler(&logsA, &slog.HandlerOptions{Level: slog.LevelWarn})), pool, vk, blob, cfg, nil)
	if err != nil {
		return fail("handler", err)
	}
	srv = httptest.NewServer(h)
	defer srv.Close()
	vkB := realtime.NewValkey(addr)
	defer vkB.Close()
	cfg.WatchHeartbeat = time.Hour
	hB, err := newHandler(discard, pool, vkB, blob, cfg, nil)
	if err != nil {
		return fail("handler B", err)
	}
	srvB := httptest.NewServer(hB)
	defer srvB.Close()
	syncc = syncvaultv1connect.NewSyncServiceClient(srv.Client(), srv.URL)
	syncB = syncvaultv1connect.NewSyncServiceClient(srvB.Client(), srvB.URL)
	authc = syncvaultv1connect.NewAuthServiceClient(srv.Client(), srv.URL)
	devc = syncvaultv1connect.NewDeviceServiceClient(srv.Client(), srv.URL)
	filec = syncvaultv1connect.NewFileServiceClient(srv.Client(), srv.URL)
	upc = syncvaultv1connect.NewUploadServiceClient(srv.Client(), srv.URL)
	sharec = syncvaultv1connect.NewShareServiceClient(srv.Client(), srv.URL)
	linkc = syncvaultv1connect.NewLinkServiceClient(srv.Client(), srv.URL)
	acctc = syncvaultv1connect.NewAccountServiceClient(srv.Client(), srv.URL)
	keyc = syncvaultv1connect.NewKeyServiceClient(srv.Client(), srv.URL)
	return m.Run()
}

var seq atomic.Int64

// logsA collects instance A's warnings and errors.
var logsA lockedBuffer

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newEmail() string {
	return fmt.Sprintf("user%d-%d@Example.com", time.Now().UnixNano(), seq.Add(1))
}

func device(platform string) *v1.DeviceInfo {
	return &v1.DeviceInfo{Name: "Test " + platform, Platform: platform, ClientVersion: "test"}
}

// resetLimits clears the login rate-limit counters: every test logs in from 127.0.0.1.
func resetLimits(t *testing.T) {
	t.Helper()
	c, err := vk.Client()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Do(t.Context(), c.B().Flushall().Build()).Error(); err != nil {
		t.Fatal(err)
	}
}

func register(t *testing.T, email, platform string) *connect.Response[v1.RegisterResponse] {
	t.Helper()
	res, err := authc.Register(t.Context(), connect.NewRequest(&v1.RegisterRequest{
		Email: email, Password: "correct horse", DisplayName: "Tester", Device: device(platform),
	}))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return res
}

func login(t *testing.T, email, password string, dev *v1.DeviceInfo) (*v1.Session, error) {
	t.Helper()
	res, err := authc.Login(t.Context(), connect.NewRequest(&v1.LoginRequest{Email: email, Password: password, Device: dev}))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetSession(), nil
}

func bearer[T any](msg *T, access string) *connect.Request[T] {
	r := connect.NewRequest(msg)
	r.Header().Set("Authorization", "Bearer "+access)
	return r
}

func wantCode(t *testing.T, err error, want connect.Code) {
	t.Helper()
	if got := connect.CodeOf(err); err == nil || got != want {
		t.Fatalf("want %v, got %v (%v)", want, got, err)
	}
}

func checkSession(t *testing.T, s *v1.Session, wantRefreshInBody bool) {
	t.Helper()
	if s.GetAccessToken() == "" || s.GetUserId() == "" || s.GetDeviceId() == "" || !s.GetAccessExpiresAt().IsValid() {
		t.Fatalf("incomplete session %v", s)
	}
	if d := time.Until(s.GetAccessExpiresAt().AsTime()); d < 14*time.Minute || d > 15*time.Minute {
		t.Fatalf("access expiry in %v, want 15 min", d)
	}
	if (s.GetRefreshToken() != "") != wantRefreshInBody {
		t.Fatalf("refresh token in body = %v, want %v", s.GetRefreshToken() != "", wantRefreshInBody)
	}
}

func TestRegisterCreatesRootNamespace(t *testing.T) {
	email := newEmail()
	s := register(t, email, "linux").Msg.GetSession()
	checkSession(t, s, true)

	var kind, role string
	err := pool.QueryRow(t.Context(), `
		SELECT n.kind, m.role FROM users u
		JOIN namespaces n ON n.id = u.root_namespace_id AND n.owner_id = u.id
		JOIN namespace_members m ON m.namespace_id = n.id AND m.user_id = u.id AND m.mount_name IS NULL
		WHERE u.id = $1`, s.GetUserId()).Scan(&kind, &role)
	if err != nil || kind != "root" || role != "owner" {
		t.Fatalf("root namespace: kind=%q role=%q err=%v", kind, role, err)
	}

	_, err = authc.Register(t.Context(), connect.NewRequest(&v1.RegisterRequest{
		Email: strings.ToUpper(email), Password: "another pw", DisplayName: "Dup", Device: device("web"),
	}))
	wantCode(t, err, connect.CodeAlreadyExists)
}

func TestLogin(t *testing.T) {
	resetLimits(t)
	email := newEmail()
	first := register(t, email, "macos").Msg.GetSession()

	s, err := login(t, strings.ToLower(email), "correct horse", &v1.DeviceInfo{Name: "Mac", Platform: "macos", DeviceId: first.GetDeviceId()})
	if err != nil {
		t.Fatal(err)
	}
	checkSession(t, s, true)
	if s.GetDeviceId() != first.GetDeviceId() {
		t.Fatal("device_id of an active own device was not reused")
	}
	s2, err := login(t, email, "correct horse", device("windows")) // empty device_id: a new device
	if err != nil || s2.GetDeviceId() == first.GetDeviceId() {
		t.Fatalf("want a new device, got %v %v", s2, err)
	}

	_, err = login(t, email, "wrong horse", device("macos"))
	wantCode(t, err, connect.CodeUnauthenticated)
	_, err = login(t, newEmail(), "correct horse", device("macos"))
	wantCode(t, err, connect.CodeUnauthenticated)

	_, err = devc.ListDevices(t.Context(), connect.NewRequest(&v1.ListDevicesRequest{}))
	wantCode(t, err, connect.CodeUnauthenticated)
	_, err = devc.ListDevices(t.Context(), bearer(&v1.ListDevicesRequest{}, s.GetAccessToken()+"x"))
	wantCode(t, err, connect.CodeUnauthenticated)
}

func TestLoginRateLimit(t *testing.T) {
	resetLimits(t)
	email := newEmail()
	register(t, email, "linux")
	for i := range 5 {
		_, err := login(t, email, "wrong horse", device("linux"))
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	_, err := login(t, email, "correct horse", device("linux"))
	wantCode(t, err, connect.CodeResourceExhausted)
	var ce *connect.Error
	if !errors.As(err, &ce) {
		t.Fatal(err)
	}
	found := false
	for _, d := range ce.Details() {
		if v, err := d.Value(); err == nil {
			if ed, ok := v.(*v1.ErrorDetail); ok && ed.GetReason() == v1.ErrorReason_ERROR_REASON_RATE_LIMITED {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("RATE_LIMITED detail missing")
	}
}

func refresh(t *testing.T, token string) (*v1.Session, error) {
	t.Helper()
	res, err := authc.Refresh(t.Context(), connect.NewRequest(&v1.RefreshRequest{RefreshToken: token}))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetSession(), nil
}

func TestRefreshRotationAndReuseDetection(t *testing.T) {
	s0 := register(t, newEmail(), "linux").Msg.GetSession()
	s1, err := refresh(t, s0.GetRefreshToken())
	if err != nil {
		t.Fatal(err)
	}
	checkSession(t, s1, true)
	if s1.GetRefreshToken() == s0.GetRefreshToken() || s1.GetDeviceId() != s0.GetDeviceId() {
		t.Fatal("refresh did not rotate within the same device")
	}
	_, err = refresh(t, s0.GetRefreshToken()) // replaying the rotated token...
	wantCode(t, err, connect.CodeUnauthenticated)
	_, err = refresh(t, s1.GetRefreshToken()) // ...revokes the whole family, including the newest token
	wantCode(t, err, connect.CodeUnauthenticated)
	_, err = refresh(t, "not-a-token")
	wantCode(t, err, connect.CodeUnauthenticated)
}

func TestRevokeDeviceCutsAccessAndRefresh(t *testing.T) {
	a := register(t, newEmail(), "linux").Msg.GetSession()
	res, err := devc.RegisterDevice(t.Context(), bearer(&v1.RegisterDeviceRequest{Device: device("windows")}, a.GetAccessToken()))
	if err != nil {
		t.Fatal(err)
	}
	b := res.Msg.GetSession()
	checkSession(t, b, true)
	if b.GetDeviceId() == a.GetDeviceId() || res.Msg.GetDevice().GetId() != b.GetDeviceId() {
		t.Fatal("RegisterDevice did not create a separate device")
	}
	if _, err := devc.ListDevices(t.Context(), bearer(&v1.ListDevicesRequest{}, b.GetAccessToken())); err != nil {
		t.Fatal(err)
	}

	if _, err := devc.RevokeDevice(t.Context(), bearer(&v1.RevokeDeviceRequest{DeviceId: b.GetDeviceId()}, a.GetAccessToken())); err != nil {
		t.Fatal(err)
	}
	_, err = devc.ListDevices(t.Context(), bearer(&v1.ListDevicesRequest{}, b.GetAccessToken()))
	wantCode(t, err, connect.CodeUnauthenticated) // the unexpired JWT is refused at once
	_, err = refresh(t, b.GetRefreshToken())
	wantCode(t, err, connect.CodeUnauthenticated)

	list, err := devc.ListDevices(t.Context(), bearer(&v1.ListDevicesRequest{}, a.GetAccessToken()))
	if err != nil || len(list.Msg.GetDevices()) != 1 {
		t.Fatalf("device A should still work and see only itself: %v %v", list, err)
	}
	_, err = devc.RevokeDevice(t.Context(), bearer(&v1.RevokeDeviceRequest{DeviceId: b.GetDeviceId()}, a.GetAccessToken()))
	wantCode(t, err, connect.CodeNotFound)
}

func TestDevicesScopedToOwner(t *testing.T) {
	x := register(t, newEmail(), "linux").Msg.GetSession()
	y := register(t, newEmail(), "web").Msg.GetSession()

	list, err := devc.ListDevices(t.Context(), bearer(&v1.ListDevicesRequest{}, y.GetAccessToken()))
	if err != nil || len(list.Msg.GetDevices()) != 1 || list.Msg.GetDevices()[0].GetId() != y.GetDeviceId() || !list.Msg.GetDevices()[0].GetCurrent() {
		t.Fatalf("Y should see exactly its current device: %v %v", list, err)
	}
	_, err = devc.RenameDevice(t.Context(), bearer(&v1.RenameDeviceRequest{DeviceId: x.GetDeviceId(), Name: "pwned"}, y.GetAccessToken()))
	wantCode(t, err, connect.CodeNotFound)
	_, err = devc.RevokeDevice(t.Context(), bearer(&v1.RevokeDeviceRequest{DeviceId: x.GetDeviceId()}, y.GetAccessToken()))
	wantCode(t, err, connect.CodeNotFound)
	_, err = devc.RenameDevice(t.Context(), bearer(&v1.RenameDeviceRequest{DeviceId: "not-a-uuid", Name: "x"}, y.GetAccessToken()))
	wantCode(t, err, connect.CodeNotFound)

	r, err := devc.RenameDevice(t.Context(), bearer(&v1.RenameDeviceRequest{DeviceId: x.GetDeviceId(), Name: "  Work laptop "}, x.GetAccessToken()))
	if err != nil || r.Msg.GetDevice().GetName() != "Work laptop" || !r.Msg.GetDevice().GetCurrent() {
		t.Fatalf("rename: %v %v", r, err)
	}
	_, err = devc.RenameDevice(t.Context(), bearer(&v1.RenameDeviceRequest{DeviceId: x.GetDeviceId(), Name: ""}, x.GetAccessToken()))
	wantCode(t, err, connect.CodeInvalidArgument)
}

func refreshCookie(t *testing.T, h http.Header) *http.Cookie {
	t.Helper()
	for _, line := range h.Values("Set-Cookie") {
		if c, err := http.ParseSetCookie(line); err == nil && c.Name == "sv_refresh" {
			return c
		}
	}
	t.Fatalf("no sv_refresh cookie in %v", h.Values("Set-Cookie"))
	return nil
}

func TestWebSessionUsesCookie(t *testing.T) {
	res := register(t, newEmail(), "web")
	checkSession(t, res.Msg.GetSession(), false)
	c := refreshCookie(t, res.Header())
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/syncvault.v1.AuthService/" ||
		c.MaxAge != 30*24*3600 || c.Value == "" {
		t.Fatalf("cookie attributes: %+v", c)
	}

	req := connect.NewRequest(&v1.RefreshRequest{})
	req.Header().Set("Cookie", "theme=dark; sv_refresh="+c.Value)
	r1, err := authc.Refresh(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	checkSession(t, r1.Msg.GetSession(), false)
	c2 := refreshCookie(t, r1.Header())
	if c2.Value == c.Value {
		t.Fatal("cookie not rotated")
	}

	out := connect.NewRequest(&v1.LogoutRequest{})
	out.Header().Set("Cookie", "sv_refresh="+c2.Value)
	lo, err := authc.Logout(t.Context(), out)
	if err != nil {
		t.Fatal(err)
	}
	if cleared := refreshCookie(t, lo.Header()); cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Fatalf("logout did not clear the cookie: %+v", cleared)
	}
	again := connect.NewRequest(&v1.RefreshRequest{})
	again.Header().Set("Cookie", "sv_refresh="+c2.Value)
	_, err = authc.Refresh(t.Context(), again)
	wantCode(t, err, connect.CodeUnauthenticated)
}

func TestPasskeyChallenges(t *testing.T) {
	begin := func() string {
		res, err := authc.BeginPasskeyLogin(t.Context(), connect.NewRequest(&v1.BeginPasskeyLoginRequest{Email: "nobody@example.com"}))
		if err != nil {
			t.Fatal(err)
		}
		var opts map[string]any
		if err := json.Unmarshal([]byte(res.Msg.GetOptionsJson()), &opts); err != nil || opts["challenge"] == "" ||
			opts["userVerification"] != "required" || opts["allowCredentials"] != nil {
			t.Fatalf("login options %s (%v)", res.Msg.GetOptionsJson(), err)
		}
		return res.Msg.GetChallengeId()
	}
	finish := func(id string) error {
		_, err := authc.FinishPasskeyLogin(t.Context(), connect.NewRequest(&v1.FinishPasskeyLoginRequest{ //nolint:gosec // deliberately bogus credential JSON, not a secret
			ChallengeId: id, CredentialJson: `{"id":"x","type":"public-key"}`, Device: device("web"),
		}))
		return err
	}

	id := begin()
	wantCode(t, finish(id), connect.CodeUnauthenticated) // bad credential, but the challenge is now spent
	wantCode(t, finish(id), connect.CodeNotFound)

	id = begin()
	if _, err := pool.Exec(t.Context(), `UPDATE webauthn_challenges SET expires_at = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	wantCode(t, finish(id), connect.CodeNotFound)

	var ttl float64
	id = begin()
	if err := pool.QueryRow(t.Context(), `SELECT extract(epoch FROM expires_at - created_at) FROM webauthn_challenges WHERE id = $1`, id).Scan(&ttl); err != nil || ttl != 300 {
		t.Fatalf("challenge lifetime %vs, want 300 (%v)", ttl, err)
	}

	taken := newEmail()
	register(t, taken, "web")
	_, err := authc.BeginPasskeyRegistration(t.Context(), connect.NewRequest(&v1.BeginPasskeyRegistrationRequest{Email: taken, DisplayName: "Dup"}))
	wantCode(t, err, connect.CodeAlreadyExists)

	reg, err := authc.BeginPasskeyRegistration(t.Context(), connect.NewRequest(&v1.BeginPasskeyRegistrationRequest{Email: newEmail(), DisplayName: "New"}))
	if err != nil {
		t.Fatal(err)
	}
	var opts struct {
		Challenge string `json:"challenge"`
		User      struct {
			ID string `json:"id"`
		} `json:"user"`
		AuthenticatorSelection struct {
			ResidentKey      string `json:"residentKey"`
			UserVerification string `json:"userVerification"`
		} `json:"authenticatorSelection"`
	}
	if err := json.Unmarshal([]byte(reg.Msg.GetOptionsJson()), &opts); err != nil || opts.Challenge == "" || opts.User.ID == "" ||
		opts.AuthenticatorSelection.ResidentKey != "required" || opts.AuthenticatorSelection.UserVerification != "required" {
		t.Fatalf("creation options %s (%v)", reg.Msg.GetOptionsJson(), err)
	}
	// A sign-up challenge cannot be finished by a signed-in caller (that path adds passkeys to their own account).
	other := register(t, newEmail(), "linux").Msg.GetSession()
	_, err = authc.FinishPasskeyRegistration(t.Context(), bearer(&v1.FinishPasskeyRegistrationRequest{
		ChallengeId: reg.Msg.GetChallengeId(), CredentialJson: "{}",
	}, other.GetAccessToken()))
	wantCode(t, err, connect.CodePermissionDenied)
}
