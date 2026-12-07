// Package retention enforces the spec's retention policy: trash is purged after 30 days, and versions older
// than 30 days are pruned to the newest 50 per file. Freed chunks are left at ref_count 0 for chunk GC (CP9).
// It also compacts the change log to 90 days.
package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

// ChangeLogRetention is how long change_log rows are kept (spec: "compacted after 90 days").
const ChangeLogRetention = 90 * 24 * time.Hour

// Result counts what one run removed. Seqs holds the new latest seq of each namespace whose trash was purged.
type Result struct {
	TrashItems, Versions, Changes int64
	Seqs                          map[pgtype.UUID]int64
}

// RunOnce applies the policy as of now. If another server instance is running it, it does nothing.
func RunOnce(ctx context.Context, pool *pgxpool.Pool, now time.Time) (Result, error) {
	r := Result{Seqs: map[pgtype.UUID]int64{}}
	err := db.InTx(ctx, pool, func(q *db.Queries) error {
		ok, err := q.TryRetentionLock(ctx)
		if err != nil || !ok {
			return err
		}
		// Trash and versions share the 30-day window (files.TrashRetention).
		cutoff := pgtype.Timestamptz{Time: now.Add(-files.TrashRetention), Valid: true}
		nss, err := q.TrashNamespacesBefore(ctx, cutoff)
		if err != nil {
			return err
		}
		for _, ns := range nss { // sorted, so two holders of several tree locks can't deadlock
			if err := q.LockNamespaceTree(ctx, ns); err != nil {
				return err
			}
		}
		purged, err := q.PurgeTrashBefore(ctx, cutoff)
		if err != nil {
			return err
		}
		r.TrashItems = int64(len(purged))
		byNS := map[pgtype.UUID][]pgtype.UUID{}
		for _, p := range purged {
			byNS[p.NamespaceID] = append(byNS[p.NamespaceID], p.ID)
		}
		for ns, ids := range byNS {
			if r.Seqs[ns], err = files.Changes(ctx, q, ns, ids, "delete", 0, pgtype.UUID{}); err != nil {
				return err
			}
		}
		if r.Versions, err = q.PruneVersions(ctx, cutoff); err != nil {
			return err
		}
		r.Changes, err = q.CompactChangeLog(ctx, pgtype.Timestamptz{Time: now.Add(-ChangeLogRetention), Valid: true})
		return err
	})
	return r, err
}

// Run applies the policy at start and then every interval until ctx is done.
func Run(ctx context.Context, pool *pgxpool.Pool, vk *realtime.Valkey, log *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if r, err := RunOnce(ctx, pool, time.Now()); err != nil {
			if ctx.Err() == nil {
				log.ErrorContext(ctx, "retention run failed", "err", err)
			}
		} else {
			for ns, seq := range r.Seqs {
				files.Publish(ctx, log, vk, ns, seq)
			}
			if r.TrashItems > 0 || r.Versions > 0 || r.Changes > 0 {
				log.InfoContext(ctx, "retention run", "trash_items", r.TrashItems, "versions", r.Versions, "changes", r.Changes)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
