package gc

import (
	"context"
	"time"

	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
)

// Schedule is how often each job runs.
type Schedule struct {
	Sweep, MarkSweep, Orphans, Scrub time.Duration
	// HeavyDelay postpones the first run of the full-table jobs after startup (default 5 minutes).
	HeavyDelay time.Duration
}

// Run starts the jobs and the storage-stats poller, and returns when ctx is done. A restart re-runs the jobs
// (the schedule is not persisted), which is harmless: every job is idempotent.
func (g *GC) Run(ctx context.Context, s Schedule) {
	delay := orDefault(s.HeavyDelay, 5*time.Minute)
	jobs := []struct {
		name         string
		every, first time.Duration
		run          func(context.Context) error
	}{
		{"sweep", s.Sweep, 0, func(ctx context.Context) error { _, err := g.Sweep(ctx); return err }},
		{"mark_sweep", s.MarkSweep, delay, func(ctx context.Context) error { _, err := g.MarkSweep(ctx); return err }},
		{"orphans", s.Orphans, delay, func(ctx context.Context) error { _, err := g.Orphans(ctx); return err }},
		{"scrub", s.Scrub, delay, func(ctx context.Context) error { _, err := g.Scrub(ctx); return err }},
	}
	for _, j := range jobs {
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(j.first):
			}
			t := time.NewTicker(j.every)
			defer t.Stop()
			for {
				if err := j.run(ctx); err != nil {
					if ctx.Err() != nil {
						return
					}
					metrics.GCErrors.WithLabelValues(j.name).Inc()
					g.Log.ErrorContext(ctx, "gc job failed", "job", j.name, "err", err)
				} else {
					metrics.GCLastRun.WithLabelValues(j.name).Set(float64(time.Now().Unix()))
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}
	go metrics.PollChunkStats(ctx, 30*time.Second, func(ctx context.Context) (metrics.ChunkStats, error) {
		r, err := db.New(g.Pool).ChunkStats(ctx)
		return metrics.ChunkStats{Chunks: r.Chunks, UniqueBytes: r.UniqueBytes, StoredBytes: r.StoredBytes, ReferencedBytes: r.ReferencedBytes}, err
	})
}
