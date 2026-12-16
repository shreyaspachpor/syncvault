// Package users creates accounts.
package users

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
)

// ErrEmailTaken means another account already uses the email (compared case-insensitively).
var ErrEmailTaken = errors.New("email already registered")

// Create inserts a user with their root namespace and owner membership; q must be inside a transaction.
// An invalid id gets a fresh uuidv7; passkey sign-up passes the id it already used as the WebAuthn user handle.
// passwordHash is nil for passkey-only accounts; quota is the new account's quota_bytes.
func Create(ctx context.Context, q *db.Queries, id pgtype.UUID, email string, passwordHash *string, displayName string, quota int64) (pgtype.UUID, error) {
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
