// Package auth implements sign-up, login (password and passkey), sessions and the auth interceptor.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
)

const (
	accessTTL  = 15 * time.Minute
	refreshTTL = 30 * 24 * time.Hour
	// Web sessions keep the refresh token in this HttpOnly cookie, sent only to AuthService RPCs.
	refreshCookie     = "sv_refresh"
	refreshCookiePath = "/syncvault.v1.AuthService/"
)

type claims struct {
	jwt.RegisteredClaims
	DeviceID string `json:"did"`
	// Demo marks a session from StartDemo, which may only read.
	Demo bool `json:"demo,omitempty"`
}

// Tokens signs access JWTs (HS256) and issues refresh tokens.
type Tokens struct {
	secret []byte
	now    func() time.Time
}

// NewTokens returns a Tokens signing with secret.
func NewTokens(secret []byte) *Tokens { return &Tokens{secret: secret, now: time.Now} }

// Access returns a signed access token for the user on the device, and its expiry.
func (t *Tokens) Access(userID, deviceID string) (string, time.Time, error) {
	return t.access(userID, deviceID, false)
}

func (t *Tokens) access(userID, deviceID string, demo bool) (string, time.Time, error) {
	now := t.now()
	exp := now.Add(accessTTL)
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		RegisteredClaims: jwt.RegisteredClaims{Subject: userID, IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(exp)},
		DeviceID:         deviceID,
		Demo:             demo,
	}).SignedString(t.secret)
	return s, exp, err
}

// Verify checks an access token's signature, algorithm and expiry and returns its user and device IDs,
// and whether it is a demo session.
func (t *Tokens) Verify(token string) (userID, deviceID string, demo bool, err error) {
	var c claims
	_, err = jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(t.now))
	if err != nil {
		return "", "", false, err
	}
	if c.Subject == "" || c.DeviceID == "" {
		return "", "", false, errors.New("token lacks user or device")
	}
	return c.Subject, c.DeviceID, c.Demo, nil
}

// Issue binds a new refresh-token family to a device and returns the session; q must be inside a transaction.
// With reuse, dev.DeviceId names one of the user's active devices to keep using; otherwise a device is created.
func (t *Tokens) Issue(ctx context.Context, q *db.Queries, userID pgtype.UUID, dev *v1.DeviceInfo, reuse bool) (*v1.Session, db.Device, error) {
	var d db.Device
	var id pgtype.UUID
	if reuse && id.Scan(dev.GetDeviceId()) == nil {
		var err error
		d, err = q.GetActiveDevice(ctx, db.GetActiveDeviceParams{ID: id, UserID: userID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, d, err
		}
	}
	if !d.ID.Valid {
		var err error
		d, err = q.CreateDevice(ctx, db.CreateDeviceParams{UserID: userID, Name: dev.GetName(), Platform: dev.GetPlatform(), ClientVersion: dev.GetClientVersion()})
		if err != nil {
			return nil, d, err
		}
	}
	family, err := q.NewID(ctx)
	if err != nil {
		return nil, d, err
	}
	s, err := t.mint(ctx, q, userID, d.ID, family)
	return s, d, err
}

// mint stores a fresh refresh token in the family and returns the session holding it.
func (t *Tokens) mint(ctx context.Context, q *db.Queries, userID, deviceID, family pgtype.UUID) (*v1.Session, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	refresh := base64.RawURLEncoding.EncodeToString(raw)
	err := q.InsertRefreshToken(ctx, db.InsertRefreshTokenParams{
		UserID: userID, DeviceID: deviceID, TokenHash: hashRefresh(refresh), FamilyID: family,
		ExpiresAt: pgtype.Timestamptz{Time: t.now().Add(refreshTTL), Valid: true},
	})
	if err != nil {
		return nil, err
	}
	access, exp, err := t.Access(userID.String(), deviceID.String())
	if err != nil {
		return nil, err
	}
	return &v1.Session{AccessToken: access, AccessExpiresAt: timestamppb.New(exp), RefreshToken: refresh,
		UserId: userID.String(), DeviceId: deviceID.String()}, nil
}

// hashRefresh is what the database stores: a refresh token has 256 bits of entropy, so a plain SHA-256 suffices.
func hashRefresh(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Deliver moves a web session's refresh token out of the body and into the HttpOnly cookie.
func Deliver(h http.Header, s *v1.Session, platform string) {
	if platform != "web" {
		return
	}
	h.Add("Set-Cookie", cookie(s.RefreshToken, int(refreshTTL/time.Second)).String())
	s.RefreshToken = ""
}

// cookie builds the refresh cookie; maxAge < 0 deletes it.
func cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: refreshCookie, Value: value, Path: refreshCookiePath, MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode}
}

// cookieToken returns the refresh token from the request's Cookie headers, or "".
func cookieToken(h http.Header) string {
	for _, line := range h.Values("Cookie") {
		cs, _ := http.ParseCookie(line)
		for _, c := range cs {
			if c.Name == refreshCookie {
				return c.Value
			}
		}
	}
	return ""
}
