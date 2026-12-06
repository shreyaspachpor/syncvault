// Package db holds the sqlc-generated queries (from server/queries) and the InTx helper.
package db

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// InTx runs fn in one transaction: committed if fn returns nil, rolled back otherwise.
// (Hand-written; sqlc generate leaves this file alone.)
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(q *Queries) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
