package auth

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/shreyaspachpor/syncvault/client/internal/keychain"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

type memStore struct {
	mu    sync.Mutex
	saved []keychain.Credentials
	fail  bool
}

func (m *memStore) Load(string) (keychain.Credentials, error) {
	return keychain.Credentials{UserID: "u", DeviceID: "d", RefreshToken: "r0"}, nil
}

func (m *memStore) Save(_ string, c keychain.Credentials) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("keychain locked")
	}
	m.saved = append(m.saved, c)
	return nil
}

func (m *memStore) Delete(string) error { return nil }

func TestTokenRotatesAndPersistsBeforeUse(t *testing.T) {
	store := &memStore{}
	var calls atomic.Int32
	var seen []string
	refresh := func(_ context.Context, rt string) (*v1.Session, error) {
		n := calls.Add(1)
		seen = append(seen, rt)
		return &v1.Session{
			AccessToken:     "a" + string(rune('0'+n)),
			RefreshToken:    "r" + string(rune('0'+n)),
			AccessExpiresAt: timestamppb.New(time.Now().Add(15 * time.Minute)),
		}, nil
	}
	ts, err := NewTokenSource("https://x", store, refresh)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "a1" {
		t.Fatalf("token = %q, %v", tok, err)
	}
	if len(store.saved) != 1 || store.saved[0].RefreshToken != "r1" {
		t.Fatalf("rotated token not persisted: %+v", store.saved)
	}
	if tok, _ := ts.Token(context.Background()); tok != "a1" || calls.Load() != 1 {
		t.Fatalf("cached token not reused: %q after %d refreshes", tok, calls.Load())
	}
	ts.Invalidate()
	if tok, _ := ts.Token(context.Background()); tok != "a2" {
		t.Fatalf("after invalidate got %q", tok)
	}
	if seen[1] != "r1" {
		t.Fatalf("second refresh used %q, want the rotated r1", seen[1])
	}
}

func TestTokenNotHandedOutWhenPersistFails(t *testing.T) {
	store := &memStore{fail: true}
	var used []string
	refresh := func(_ context.Context, rt string) (*v1.Session, error) {
		used = append(used, rt)
		return &v1.Session{AccessToken: "a", RefreshToken: rt + "+", AccessExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}, nil
	}
	ts, _ := NewTokenSource("https://x", store, refresh)
	if _, err := ts.Token(context.Background()); err == nil {
		t.Fatal("expected an error when the keychain write fails")
	}
	store.fail = false
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The retry must use the rotated token kept in memory, never the spent r0 again.
	if len(used) != 2 || used[1] != "r0+" {
		t.Fatalf("refresh tokens used: %v", used)
	}
}

func TestConcurrentCallersShareOneRefresh(t *testing.T) {
	var calls atomic.Int32
	refresh := func(context.Context, string) (*v1.Session, error) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return &v1.Session{AccessToken: "a", RefreshToken: "r", AccessExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}, nil
	}
	ts, _ := NewTokenSource("https://x", &memStore{}, refresh)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := ts.Token(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("%d refreshes, want 1", calls.Load())
	}
}

func TestUnauthenticatedMeansSignedOut(t *testing.T) {
	refresh := func(context.Context, string) (*v1.Session, error) {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("revoked"))
	}
	ts, _ := NewTokenSource("https://x", &memStore{}, refresh)
	if _, err := ts.Token(context.Background()); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("err = %v, want ErrSignedOut", err)
	}
}
