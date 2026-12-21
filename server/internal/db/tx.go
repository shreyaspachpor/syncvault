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

// LockAndCountUsers takes the sign-up advisory lock (held until the transaction ends) and then counts accounts, so
// sign-ups that check a limit run one at a time. It is a separate statement so the count sees earlier commits.
// (Hand-written, not sqlc; q must be inside a transaction.)
func (q *Queries) LockAndCountUsers(ctx context.Context) (n int64, err error) {
	if _, err = q.db.Exec(ctx, `SELECT pg_advisory_xact_lock(7311001)`); err != nil {
		return 0, err
	}
	err = q.db.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}
