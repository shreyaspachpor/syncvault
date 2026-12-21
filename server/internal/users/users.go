// Package users creates accounts.
package users

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
)

// ErrEmailTaken means another account already uses the email (compared case-insensitively).
var ErrEmailTaken = errors.New("email already registered")

// ErrAccountLimit means the server already has MAX_ACCOUNTS accounts.
var ErrAccountLimit = errors.New("account limit reached")

// Full reports whether limit > 0 accounts exist (a cheap early check; Create's is the authoritative one).
func Full(ctx context.Context, pool *pgxpool.Pool, limit int) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	var n int64
	err := pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n >= int64(limit), err
}

// Create inserts a user with their root namespace and owner membership; q must be inside a transaction.
// An invalid id gets a fresh uuidv7; passkey sign-up passes the id it already used as the WebAuthn user handle.
// passwordHash is nil for passkey-only accounts; quota is the new account's quota_bytes.
// maxAccounts > 0 caps the total: the count runs behind an advisory transaction lock, so concurrent sign-ups cannot overshoot.
func Create(ctx context.Context, q *db.Queries, id pgtype.UUID, email string, passwordHash *string, displayName string, quota int64, maxAccounts int) (pgtype.UUID, error) {
	if maxAccounts > 0 {
		if n, err := q.LockAndCountUsers(ctx); err != nil {
			return id, err
		} else if n >= int64(maxAccounts) {
			return id, ErrAccountLimit
		}
	}
	if !id.Valid {
		var err error
		if id, err = q.NewID(ctx); err != nil {
			return id, err
		}
	}
	_, err := q.CreateUser(ctx, db.CreateUserParams{ID: id, Email: email, PasswordHash: passwordHash, DisplayName: displayName, QuotaBytes: quota})
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return id, ErrEmailTaken
	}
	if err != nil {
		return id, err
	}
	ns, err := q.CreateNamespace(ctx, db.CreateNamespaceParams{Kind: "root", OwnerID: id})
	if err != nil {
		return id, err
	}
	if err := q.AddNamespaceMember(ctx, db.AddNamespaceMemberParams{NamespaceID: ns, UserID: id, Role: "owner"}); err != nil {
		return id, err
	}
	return id, q.SetRootNamespace(ctx, db.SetRootNamespaceParams{ID: id, NamespaceID: ns})
}
