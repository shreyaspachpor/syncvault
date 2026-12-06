// Package retention enforces the spec's retention policy: trash is purged after 30 days, and versions older
// than 30 days are pruned to the newest 50 per file. Freed chunks are left at ref_count 0 for chunk GC (CP9).
package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
)

// Result counts what one run removed.
type Result struct{ TrashItems, Versions int64 }

// RunOnce applies the policy as of now. If another server instance is running it, it does nothing.
func RunOnce(ctx context.Context, pool *pgxpool.Pool, now time.Time) (Result, error) {
	var r Result
	err := db.InTx(ctx, pool, func(q *db.Queries) error {
		ok, err := q.TryRetentionLock(ctx)
		if err != nil || !ok {
			return err
		}
		// Trash and versions share the 30-day window (files.TrashRetention).
		cutoff := pgtype.Timestamptz{Time: now.Add(-files.TrashRetention), Valid: true}
		if r.TrashItems, err = q.PurgeTrashBefore(ctx, cutoff); err != nil {
			return err
		}
		r.Versions, err = q.PruneVersions(ctx, cutoff)
		return err
	})
	return r, err
}

// Run applies the policy at start and then every interval until ctx is done.
func Run(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if r, err := RunOnce(ctx, pool, time.Now()); err != nil {
			if ctx.Err() == nil {
				log.ErrorContext(ctx, "retention run failed", "err", err)
			}
		} else if r.TrashItems > 0 || r.Versions > 0 {
			log.InfoContext(ctx, "retention run", "trash_items", r.TrashItems, "versions", r.Versions)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
