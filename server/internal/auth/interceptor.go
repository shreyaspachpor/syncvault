package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/httpapi"
)

// Identity is the authenticated caller.
type Identity struct{ UserID, DeviceID pgtype.UUID }

type identityKey struct{}

// IdentityFrom returns the caller set by the interceptor, if the request was authenticated.
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

// Caller returns the authenticated caller; the interceptor has already rejected anonymous calls to
// procedures that are not public, so this only fails if a handler is wired without it.
func Caller(ctx context.Context) (Identity, error) {
	id, ok := IdentityFrom(ctx)
	if !ok {
		return id, connect.NewError(connect.CodeUnauthenticated, errors.New("sign in required"))
	}
	return id, nil
}

// Every procedure needs a valid access token unless listed here (default deny).
var (
	public = map[string]bool{
		syncvaultv1connect.AuthServiceRegisterProcedure:           true,
		syncvaultv1connect.AuthServiceLoginProcedure:              true,
		syncvaultv1connect.AuthServiceBeginPasskeyLoginProcedure:  true,
		syncvaultv1connect.AuthServiceFinishPasskeyLoginProcedure: true,
		syncvaultv1connect.AuthServiceRefreshProcedure:            true,
		syncvaultv1connect.AuthServiceLogoutProcedure:             true,
		syncvaultv1connect.AuthServiceStartDemoProcedure:          true,
	}
	// Optional: authenticated means "add a passkey to my account", anonymous means passkey sign-up.
	optional = map[string]bool{
		syncvaultv1connect.AuthServiceBeginPasskeyRegistrationProcedure:  true,
		syncvaultv1connect.AuthServiceFinishPasskeyRegistrationProcedure: true,
	}
)

// Interceptor authenticates unary and streaming handlers with the same check.
type Interceptor struct {
	tokens *Tokens
	q      *db.Queries
	log    *slog.Logger
}

// NewInterceptor returns the auth interceptor.
func NewInterceptor(tokens *Tokens, q *db.Queries, log *slog.Logger) *Interceptor {
	return &Interceptor{tokens: tokens, q: q, log: log}
}

// authenticate verifies the bearer token and that its device is still active, on every request,
// so revoking a device cuts its access tokens off immediately.
func (i *Interceptor) authenticate(ctx context.Context, procedure string, h http.Header) (context.Context, error) {
	authz := h.Get("Authorization")
	if public[procedure] || (authz == "" && optional[procedure]) {
		return ctx, nil
	}
	token, ok := strings.CutPrefix(authz, "Bearer ")
	if !ok {
		return ctx, unauthenticated("missing bearer token")
	}
	uid, did, demo, err := i.tokens.Verify(token)
	if err != nil {
		return ctx, unauthenticated("invalid or expired access token")
	}
	if demo && !demoReads[procedure] {
		return ctx, connect.NewError(connect.CodePermissionDenied, errors.New("the demo is look-only"))
	}
	var id Identity
	if id.UserID.Scan(uid) != nil || id.DeviceID.Scan(did) != nil {
		return ctx, unauthenticated("invalid access token")
	}
	active, err := i.q.CheckDevice(ctx, db.CheckDeviceParams{ID: id.DeviceID, UserID: id.UserID})
	if err != nil {
		return ctx, Internal(ctx, i.log, err)
	}
	if !active {
		return ctx, unauthenticated("device revoked")
	}
	httpapi.SetIdentity(ctx, uid, did)
	return context.WithValue(ctx, identityKey{}, id), nil
}

// WrapUnary implements connect.Interceptor.
func (i *Interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if req.Spec().IsClient {
			return next(ctx, req)
		}
		ctx, err := i.authenticate(ctx, req.Spec().Procedure, req.Header())
		if err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

// WrapStreamingClient implements connect.Interceptor; the server has no streaming clients.
func (i *Interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// WrapStreamingHandler implements connect.Interceptor (WatchChanges, CP5).
func (i *Interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		ctx, err := i.authenticate(ctx, conn.Spec().Procedure, conn.RequestHeader())
		if err != nil {
			return err
		}
		return next(ctx, conn)
	}
}
