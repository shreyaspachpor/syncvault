// Package auth gets the desktop client its credentials: linking through the browser,
// password login, and access tokens refreshed from the keychain's refresh token.
package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/keychain"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
)

// ErrSignedOut means the server no longer accepts this device (revoked or logged out).
var ErrSignedOut = errors.New("this device was signed out: run `syncvault login` again")

// Refresher exchanges a refresh token for a new session (AuthService.Refresh).
type Refresher func(ctx context.Context, refreshToken string) (*v1.Session, error)

// ConnectRefresher calls AuthService.Refresh on the server.
func ConnectRefresher(c syncvaultv1connect.AuthServiceClient) Refresher {
	return func(ctx context.Context, refreshToken string) (*v1.Session, error) {
		res, err := c.Refresh(ctx, connect.NewRequest(&v1.RefreshRequest{RefreshToken: refreshToken}))
		if err != nil {
			return nil, err
		}
		return res.Msg.GetSession(), nil
	}
}

// TokenSource hands out access tokens, refreshing them (and rotating the refresh token) as needed.
type TokenSource struct {
	server  string
	store   keychain.Store
	refresh Refresher
	now     func() time.Time

	mu      sync.Mutex // serialises refreshes: a rotated refresh token must never be used twice
	creds   keychain.Credentials
	access  string
	expires time.Time
}

// NewTokenSource loads the stored credentials for server.
func NewTokenSource(server string, store keychain.Store, refresh Refresher) (*TokenSource, error) {
	c, err := store.Load(server)
	if err != nil {
		return nil, err
	}
	return &TokenSource{server: server, store: store, refresh: refresh, now: time.Now, creds: c}, nil
}

// DeviceID is this device's id on the server.
func (t *TokenSource) DeviceID() string { return t.creds.DeviceID }

// Token returns a valid access token, refreshing it when it expires within a minute.
func (t *TokenSource) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.access != "" && t.now().Add(time.Minute).Before(t.expires) {
		return t.access, nil
	}
	s, err := t.refresh(ctx, t.creds.RefreshToken)
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		return "", ErrSignedOut
	}
	if err != nil {
		return "", fmt.Errorf("refresh access token: %w", err)
	}
	// The old refresh token is now spent: keep the new one in memory first, then persist it
	// before handing out the access token, so a crash can never leave only a spent token on disk.
	t.creds.RefreshToken = s.GetRefreshToken()
	if err := t.store.Save(t.server, t.creds); err != nil {
		return "", fmt.Errorf("save rotated refresh token: %w", err)
	}
	t.access, t.expires = s.GetAccessToken(), s.GetAccessExpiresAt().AsTime()
	return t.access, nil
}

// Invalidate drops the cached access token; call it when the server answers Unauthenticated.
func (t *TokenSource) Invalidate() {
	t.mu.Lock()
	t.access = ""
	t.mu.Unlock()
}

// Bearer is a Connect interceptor that adds "Authorization: Bearer <access token>".
func (t *TokenSource) Bearer() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			tok, err := t.Token(ctx)
			if err != nil {
				return nil, err
			}
			req.Header().Set("Authorization", "Bearer "+tok)
			return next(ctx, req)
		}
	}
}
