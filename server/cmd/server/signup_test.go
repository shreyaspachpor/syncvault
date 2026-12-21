package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/config"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/users"
)

// authWith starts another server instance on the shared Postgres and Valkey with the given settings.
// Test requests come from 127.0.0.1, so TrustedProxy "localhost" makes the test the proxy.
func authWith(t *testing.T, mod func(*config.Config)) syncvaultv1connect.AuthServiceClient {
	t.Helper()
	cfg := config.Config{JWTSecret: []byte(strings.Repeat("t", 32)), WebOrigin: "http://localhost:5173", LoginRateLimit: 5}
	mod(&cfg)
	h, err := newHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), pool, vk, testBlob, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return syncvaultv1connect.NewAuthServiceClient(s.Client(), s.URL)
}

func accounts(t *testing.T) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// from sets X-Forwarded-For the way the proxy would for a visitor at ip.
func from[T any](msg *T, ip string) *connect.Request[T] {
	r := connect.NewRequest(msg)
	if ip != "" {
		r.Header().Set("X-Forwarded-For", ip)
	}
	return r
}

func registerFrom(c syncvaultv1connect.AuthServiceClient, ip, email string) error {
	_, err := c.Register(context.Background(), from(&v1.RegisterRequest{Email: email, Password: "correct horse", DisplayName: "T", Device: device("web")}, ip))
	return err
}

func loginFrom(c syncvaultv1connect.AuthServiceClient, ip, email string) error {
	_, err := c.Login(context.Background(), from(&v1.LoginRequest{Email: email, Password: "wrong horse", Device: device("web")}, ip))
	return err
}

func hasReason(err error, want v1.ErrorReason) bool {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return false
	}
	for _, d := range ce.Details() {
		if v, err := d.Value(); err == nil {
			if ed, ok := v.(*v1.ErrorDetail); ok && ed.GetReason() == want {
				return true
			}
		}
	}
	return false
}

func TestLoginLimitIsPerVisitorBehindProxy(t *testing.T) {
	resetLimits(t)
	c := authWith(t, func(cfg *config.Config) { cfg.TrustedProxy = "localhost" })
	for i := range 5 { // distinct emails, so only the per-IP counter can trip
		if err := loginFrom(c, "203.0.113.1", newEmail()); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("visitor A attempt %d: %v", i+1, err)
		}
	}
	wantCode(t, loginFrom(c, "203.0.113.1", newEmail()), connect.CodeResourceExhausted)
	if err := loginFrom(c, "203.0.113.2", newEmail()); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("visitor B shares visitor A's limit: %v", err)
	}
}

func TestForgedForwardedForDoesNotEscapeLoginLimit(t *testing.T) {
	resetLimits(t)
	c := authWith(t, func(*config.Config) {}) // no TRUSTED_PROXY: the header is never believed
	for i := range 5 {
		if err := loginFrom(c, "203.0.113."+string(rune('1'+i)), newEmail()); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	wantCode(t, loginFrom(c, "203.0.113.9", newEmail()), connect.CodeResourceExhausted)
}

func wantAccountLimit(t *testing.T, err error) {
	t.Helper()
	wantCode(t, err, connect.CodeResourceExhausted)
	if !strings.Contains(err.Error(), "Sign-ups are closed: this server has reached its account limit") ||
		hasReason(err, v1.ErrorReason_ERROR_REASON_QUOTA_EXCEEDED) { // the web app would show "Storage full" for that reason
		t.Fatalf("unexpected account-limit error: %v", err)
	}
}

func TestAccountLimit(t *testing.T) {
	resetLimits(t)
	c := authWith(t, func(cfg *config.Config) { cfg.MaxAccounts = accounts(t) + 2 })
	for range 2 {
		if err := registerFrom(c, "", newEmail()); err != nil {
			t.Fatal(err)
		}
	}
	wantAccountLimit(t, registerFrom(c, "", newEmail()))
	// A passkey sign-up is refused as it begins, before the visitor creates a passkey.
	_, err := c.BeginPasskeyRegistration(t.Context(), connect.NewRequest(&v1.BeginPasskeyRegistrationRequest{Email: newEmail(), DisplayName: "P"}))
	wantAccountLimit(t, err)
}

func TestAccountLimitHoldsUnderConcurrentSignups(t *testing.T) {
	resetLimits(t)
	base := accounts(t)
	const room, tries = 3, 8
	c := authWith(t, func(cfg *config.Config) { cfg.MaxAccounts = base + room })
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, refused := 0, 0
	note := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			ok++
		case errors.Is(err, users.ErrAccountLimit) || connect.CodeOf(err) == connect.CodeResourceExhausted:
			refused++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	for range tries { // password sign-ups through the API
		wg.Go(func() { note(registerFrom(c, "", newEmail())) })
	}
	for range tries { // the passkey sign-up insert (users.Create inside a transaction), same limit
		wg.Go(func() {
			note(db.InTx(t.Context(), pool, func(q *db.Queries) error {
				_, err := users.Create(t.Context(), q, pgtype.UUID{}, strings.ToLower(newEmail()), nil, "P", 1<<20, base+room)
				return err
			}))
		})
	}
	wg.Wait()
	if ok != room || refused != 2*tries-room || accounts(t) != base+room {
		t.Fatalf("accepted %d refused %d, accounts %d (want %d accepted, %d accounts)", ok, refused, accounts(t), room, base+room)
	}
}

func TestSignupLimitPerHour(t *testing.T) {
	resetLimits(t)
	c := authWith(t, func(cfg *config.Config) { cfg.TrustedProxy = "localhost"; cfg.SignupLimitPerHour = 2 })
	for range 2 {
		if err := registerFrom(c, "203.0.113.1", newEmail()); err != nil {
			t.Fatal(err)
		}
	}
	err := registerFrom(c, "203.0.113.1", newEmail())
	wantCode(t, err, connect.CodeResourceExhausted)
	if !hasReason(err, v1.ErrorReason_ERROR_REASON_RATE_LIMITED) {
		t.Fatalf("want RATE_LIMITED: %v", err)
	}
	if err := registerFrom(c, "203.0.113.2", newEmail()); err != nil { // another visitor is unaffected
		t.Fatal(err)
	}
	// The window is an hour, not the login limiter's minute.
	cl, err2 := vk.Client()
	if err2 != nil {
		t.Fatal(err2)
	}
	if ttl, err := cl.Do(t.Context(), cl.B().Pttl().Key("rl:ip:203.0.113.1:signup").Build()).AsInt64(); err != nil || ttl < int64(59*time.Minute/time.Millisecond) {
		t.Fatalf("signup window ttl %dms (%v)", ttl, err)
	}

	// Passkey sign-up counts at the finish step: begin freely, the third finish is refused.
	for i := range 3 {
		b, err := c.BeginPasskeyRegistration(t.Context(), connect.NewRequest(&v1.BeginPasskeyRegistrationRequest{Email: newEmail(), DisplayName: "P"}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.FinishPasskeyRegistration(t.Context(), from(&v1.FinishPasskeyRegistrationRequest{
			ChallengeId: b.Msg.GetChallengeId(), CredentialJson: "{}", Device: device("web"),
		}, "203.0.113.3"))
		if want := map[bool]connect.Code{true: connect.CodeResourceExhausted, false: connect.CodeInvalidArgument}[i == 2]; connect.CodeOf(err) != want {
			t.Fatalf("finish %d: want %v, got %v", i+1, want, err)
		}
	}
}
