package files

import (
	"context"
	"errors"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/proto"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
)

// Idempotent runs fn once per (user, key): a retry with the same key within 24 hours gets the stored
// response instead of running again. An empty key always runs fn.
// shortcut: two concurrent requests with the same new key both run fn (the first stored response wins);
// add a row lock taken before fn if clients ever send parallel retries.
func Idempotent[T any, PT interface {
	*T
	proto.Message
}](ctx context.Context, q *db.Queries, log *slog.Logger, user pgtype.UUID, key, procedure string, fn func() (PT, error)) (PT, error) {
	if key == "" {
		return fn()
	}
	if len(key) > 128 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("idempotency_key is longer than 128 bytes"))
	}
	row, err := q.GetIdempotent(ctx, db.GetIdempotentParams{UserID: user, Key: key})
	switch {
	case err == nil:
		if row.Procedure != procedure {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("idempotency_key was already used for a different call"))
		}
		out := PT(new(T))
		if err := proto.Unmarshal(row.Response, out); err != nil {
			return nil, err
		}
		return out, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	out, err := fn()
	if err != nil {
		return nil, err
	}
	b, err := proto.Marshal(out)
	if err == nil {
		_ = q.PurgeIdempotent(ctx, user) // lazy cleanup of this user's expired keys
		err = q.PutIdempotent(ctx, db.PutIdempotentParams{UserID: user, Key: key, Procedure: procedure, Response: b})
	}
	if err != nil {
		// The call itself succeeded; only its replay is lost, so a retry would run again.
		log.WarnContext(ctx, "storing idempotent response failed", "err", err)
	}
	return out, nil
}
