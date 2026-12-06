// Package namespaces authorises access: every file RPC resolves the caller's membership before touching data.
package namespaces

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
)

// NotFound is returned for anything the caller may not see, so its existence is not revealed.
func NotFound() error { return connect.NewError(connect.CodeNotFound, errors.New("not found")) }

// Access is the caller's membership in one namespace.
type Access struct {
	NamespaceID pgtype.UUID
	OwnerID     pgtype.UUID
	Role        string // owner, editor or viewer
}

// CanWrite reports whether the role may create, edit, move or delete.
func (a Access) CanWrite() bool { return a.Role == "owner" || a.Role == "editor" }

// RequireWrite returns PermissionDenied for viewers.
func (a Access) RequireWrite() error {
	if !a.CanWrite() {
		return connect.NewError(connect.CodePermissionDenied, errors.New("read-only access to this folder"))
	}
	return nil
}

// Resolve returns the caller's access to namespaceID; an empty id means the caller's root namespace.
func Resolve(ctx context.Context, q *db.Queries, userID pgtype.UUID, namespaceID string) (Access, error) {
	var ns pgtype.UUID
	if namespaceID == "" {
		root, err := q.GetRootNamespace(ctx, userID)
		if err != nil {
			return Access{}, err
		}
		ns = root
	} else if ns.Scan(namespaceID) != nil {
		return Access{}, NotFound()
	}
	return Of(ctx, q, userID, ns)
}

// Of returns the caller's access to a namespace id they already hold (e.g. from a file row).
func Of(ctx context.Context, q *db.Queries, userID, ns pgtype.UUID) (Access, error) {
	m, err := q.GetMembership(ctx, db.GetMembershipParams{NamespaceID: ns, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Access{}, NotFound()
	}
	if err != nil {
		return Access{}, err
	}
	return Access{NamespaceID: ns, OwnerID: m.OwnerID, Role: m.Role}, nil
}
