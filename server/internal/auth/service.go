package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"connectrpc.com/connect"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/users"
)

// Service implements syncvaultv1connect.AuthServiceHandler.
type Service struct {
	pool   *pgxpool.Pool
	q      *db.Queries
	tokens *Tokens
	wa     *webauthn.WebAuthn
	vk     *realtime.Valkey
	log    *slog.Logger
	// loginLimit is password-login attempts per minute, per IP and per email.
	loginLimit int
	// Quota is the quota_bytes new accounts get (QUOTA_BYTES_DEFAULT).
	Quota int64
	// TrustedProxy, MaxAccounts and SignupLimitPerHour are TRUSTED_PROXY, MAX_ACCOUNTS and SIGNUP_LIMIT_PER_HOUR.
	TrustedProxy                    string
	MaxAccounts, SignupLimitPerHour int
	// DemoEmail is DEMO_EMAIL.
	DemoEmail string
}

// clientIP is the visitor's IP behind the trusted proxy.
func (s *Service) clientIP(ctx context.Context, p connect.Peer, h http.Header) string {
	return ClientIP(ctx, s.TrustedProxy, p.Addr, h)
}

// DefaultQuota is the spec's default quota: 5 GiB.
const DefaultQuota = 5 << 30

// NewService returns the AuthService handler.
func NewService(pool *pgxpool.Pool, tokens *Tokens, wa *webauthn.WebAuthn, vk *realtime.Valkey, log *slog.Logger, loginLimit int) *Service {
	return &Service{pool: pool, q: db.New(pool), tokens: tokens, wa: wa, vk: vk, log: log, loginLimit: loginLimit, Quota: DefaultQuota}
}

func emailTaken() error {
	return connect.NewError(connect.CodeAlreadyExists, errors.New("an account with this email already exists"))
}

// issue creates a session for userID in its own transaction and wraps it for delivery.
func (s *Service) issue(ctx context.Context, userID pgtype.UUID, dev *v1.DeviceInfo) (*v1.Session, string, error) {
	var sess *v1.Session
	var d db.Device
	err := db.InTx(ctx, s.pool, func(q *db.Queries) (err error) {
		sess, d, err = s.tokens.Issue(ctx, q, userID, dev, true)
		return err
	})
	return sess, d.Platform, err
}

// Register implements AuthService.Register.
func (s *Service) Register(ctx context.Context, req *connect.Request[v1.RegisterRequest]) (*connect.Response[v1.RegisterResponse], error) {
	m := req.Msg
	email, err := normalizeEmail(m.GetEmail())
	if err != nil {
		return nil, err
	}
	if err := validPassword(m.GetPassword()); err != nil {
		return nil, err
	}
	name, err := CleanName(m.GetDisplayName(), "display_name")
	if err != nil {
		return nil, err
	}
	dev, err := ValidateDevice(m.GetDevice())
	if err != nil {
		return nil, err
	}
	if err := s.allowSignup(ctx, s.clientIP(ctx, req.Peer(), req.Header())); err != nil {
		return nil, err
	}
	hash, err := HashPassword(m.GetPassword())
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	var sess *v1.Session
	var d db.Device
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		uid, err := users.Create(ctx, q, pgtype.UUID{}, email, &hash, name, s.Quota, s.MaxAccounts)
		if err != nil {
			return err
		}
		sess, d, err = s.tokens.Issue(ctx, q, uid, dev, false)
		return err
	})
	if errors.Is(err, users.ErrEmailTaken) {
		return nil, emailTaken()
	}
	if errors.Is(err, users.ErrAccountLimit) {
		return nil, errAccountLimit()
	}
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	res := connect.NewResponse(&v1.RegisterResponse{Session: sess})
	Deliver(res.Header(), sess, d.Platform)
	return res, nil
}

// Login implements AuthService.Login.
func (s *Service) Login(ctx context.Context, req *connect.Request[v1.LoginRequest]) (*connect.Response[v1.LoginResponse], error) {
	m := req.Msg
	email, err := normalizeEmail(m.GetEmail())
	if err != nil {
		return nil, err
	}
	if err := validPassword(m.GetPassword()); err != nil {
		return nil, err
	}
	dev, err := ValidateDevice(m.GetDevice())
	if err != nil {
		return nil, err
	}
	if err := s.allowLogin(ctx, s.clientIP(ctx, req.Peer(), req.Header()), email); err != nil {
		return nil, err
	}
	u, err := s.q.GetUserByEmail(ctx, email)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, Internal(ctx, s.log, err)
	}
	hash := dummyHash
	if err == nil && u.PasswordHash != nil {
		hash = *u.PasswordHash
	}
	if !VerifyPassword(hash, m.GetPassword()) || err != nil || u.PasswordHash == nil {
		return nil, unauthenticated("invalid email or password")
	}
	sess, platform, err := s.issue(ctx, u.ID, dev)
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	res := connect.NewResponse(&v1.LoginResponse{Session: sess})
	Deliver(res.Header(), sess, platform)
	return res, nil
}

// errNoSession marks a refresh token that is unknown, expired, or bound to a revoked device.
var errNoSession = errors.New("no valid session")

// Refresh implements AuthService.Refresh: rotation with reuse detection.
func (s *Service) Refresh(ctx context.Context, req *connect.Request[v1.RefreshRequest]) (*connect.Response[v1.RefreshResponse], error) {
	token := req.Msg.GetRefreshToken()
	if token == "" {
		token = cookieToken(req.Header())
	}
	if token == "" {
		return nil, unauthenticated("no refresh token")
	}
	var sess *v1.Session
	var platform string
	var reused bool
	err := db.InTx(ctx, s.pool, func(q *db.Queries) error {
		rt, err := q.GetRefreshTokenForUpdate(ctx, hashRefresh(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSession
		}
		if err != nil {
			return err
		}
		if rt.RevokedAt.Valid {
			// A rotated token came back: someone holds a stolen copy, so end every session in the family.
			reused = true
			return q.RevokeFamily(ctx, rt.FamilyID)
		}
		if !rt.ExpiresAt.Time.After(s.tokens.now()) || rt.DeviceRevokedAt.Valid {
			return errNoSession
		}
		if err := q.RevokeRefreshToken(ctx, rt.ID); err != nil {
			return err
		}
		platform = rt.Platform
		sess, err = s.tokens.mint(ctx, q, rt.UserID, rt.DeviceID, rt.FamilyID)
		return err
	})
	if reused {
		s.log.WarnContext(ctx, "refresh token reuse detected; token family revoked")
	}
	if reused || errors.Is(err, errNoSession) {
		return nil, unauthenticated("session expired, sign in again")
	}
	if err != nil {
		return nil, Internal(ctx, s.log, err)
	}
	res := connect.NewResponse(&v1.RefreshResponse{Session: sess})
	Deliver(res.Header(), sess, platform)
	return res, nil
}

// Logout implements AuthService.Logout. Unknown tokens succeed, so retries are harmless.
func (s *Service) Logout(ctx context.Context, req *connect.Request[v1.LogoutRequest]) (*connect.Response[v1.LogoutResponse], error) {
	token := req.Msg.GetRefreshToken()
	res := connect.NewResponse(&v1.LogoutResponse{})
	if token == "" {
		token = cookieToken(req.Header())
		res.Header().Add("Set-Cookie", cookie("", -1).String())
	}
	if token != "" {
		if err := s.q.RevokeFamilyByToken(ctx, hashRefresh(token)); err != nil {
			return nil, Internal(ctx, s.log, err)
		}
	}
	return res, nil
}
