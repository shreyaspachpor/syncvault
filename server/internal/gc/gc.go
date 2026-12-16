// Package gc reclaims chunk storage (spec "Chunk garbage collection"):
//   - Sweep deletes chunks that have had ref_count = 0 for longer than the grace period;
//   - MarkSweep recounts every chunk's references from version_chunks, repairs drift and reports it;
//   - Orphans deletes bucket objects that have no chunks row after the orphan age;
//   - Scrub re-reads the next batch of chunks, walking the table across runs, and verifies their BLAKE3 hash.
//
// Every job takes one Postgres advisory lock first, so only one server instance runs GC at a time. Chunks of
// deleted accounts and copies released by sharing or cross-namespace moves (ADR 0008) are reclaimed by Sweep
// and Orphans like any other.
package gc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

// GC holds the dependencies and timings of the jobs. Zero timings fall back to the spec's values.
type GC struct {
	Pool *pgxpool.Pool
	Blob storage.Blob
	Log  *slog.Logger
	// Now is the clock; tests move it to age chunks and objects without waiting.
	Now func() time.Time
	// Grace is how long a chunk must stay unreferenced before it is deleted (default 24h).
	Grace time.Duration
	// OrphanAge is how old an object without a chunks row must be before it is deleted (default 48h).
	OrphanAge time.Duration
	// Batch is how many rows or objects one step handles (default 500).
	Batch int32
	// ScrubSample is how many chunks one scrub run verifies (default 500).
	ScrubSample int32
	// OrphanPages is how many pages of Batch bucket keys one orphan run walks before it stops and leaves its
	// position for the next run (default 1000).
	OrphanPages int32
}

func (g *GC) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func orDefault[T int32 | time.Duration](v, def T) T {
	if v > 0 {
		return v
	}
	return def
}

// locked runs fn while holding the GC advisory lock; it reports false without running fn if another instance holds it.
func (g *GC) locked(ctx context.Context, fn func() error) (bool, error) {
	conn, err := g.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('syncvault:gc', 0))`).Scan(&ok); err != nil || !ok {
		return false, err
	}
	defer func() { // a dropped connection releases the lock by itself
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended('syncvault:gc', 0))`)
	}()
	return true, fn()
}

// Sweep deletes unreferenced chunks older than the grace period from storage, then from the table, crediting their
// owners' used_bytes in the same transaction. It returns the number of chunks deleted.
func (g *GC) Sweep(ctx context.Context) (int64, error) {
	var total int64
	_, err := g.locked(ctx, func() error {
		cutoff := pgtype.Timestamptz{Time: g.now().Add(-orDefault(g.Grace, 24*time.Hour)), Valid: true}
		for {
			n, err := g.sweepBatch(ctx, cutoff)
			total += n
			if err != nil || n == 0 {
				return err
			}
		}
	})
	return total, err
}

func (g *GC) sweepBatch(ctx context.Context, cutoff pgtype.Timestamptz) (int64, error) {
	var deleted int64
	err := db.InTx(ctx, g.Pool, func(q *db.Queries) error {
		rows, err := q.LockExpiredChunks(ctx, db.LockExpiredChunksParams{Cutoff: cutoff, Batch: orDefault(g.Batch, 500)})
		if err != nil || len(rows) == 0 {
			return err
		}
		// Objects first: a failed delete leaves its row, so the next run retries it.
		p := db.DeleteChunksParams{}
		for _, r := range rows {
			if err := g.Blob.Delete(ctx, r.StorageKey); err != nil {
				g.Log.WarnContext(ctx, "gc: object delete failed", "key", r.StorageKey, "err", err)
				continue
			}
			p.Namespaces = append(p.Namespaces, r.NamespaceID)
			p.Hashes = append(p.Hashes, r.Hash)
		}
		if len(p.Hashes) == 0 {
			return errors.New("gc: no object could be deleted")
		}
		res, err := q.DeleteChunks(ctx, p)
		if err != nil {
			return err
		}
		deleted = res.Deleted
		metrics.GCDeletedChunks.Add(float64(res.Deleted))
		metrics.GCDeletedBytes.Add(float64(res.Bytes))
		return nil
	})
	return deleted, err
}

// Drift is the result of one mark-and-sweep.
type Drift struct {
	Found, Repaired, MissingRows int64
}

// MarkSweep recounts references from version_chunks and repairs every chunk whose ref_count is wrong. Each repair
// recounts under a row lock, so a commit running at the same time is never overwritten.
func (g *GC) MarkSweep(ctx context.Context) (Drift, error) {
	var d Drift
	_, err := g.locked(ctx, func() error {
		batch := orDefault(g.Batch, 500)
		for {
			rows, err := db.New(g.Pool).ChunkRefDrift(ctx, batch)
			if err != nil || len(rows) == 0 {
				return err
			}
			d.Found += int64(len(rows))
			p := db.RepairChunkRefsParams{}
			for _, r := range rows {
				g.Log.WarnContext(ctx, "gc: ref_count drift", "namespace_id", uuidString(r.NamespaceID), "chunk", r.Hash, "ref_count", r.RefCount, "actual", r.Actual)
				p.Namespaces = append(p.Namespaces, r.NamespaceID)
				p.Hashes = append(p.Hashes, r.Hash)
			}
			var fixed int64
			err = db.InTx(ctx, g.Pool, func(q *db.Queries) error {
				if err := q.LockChunks(ctx, db.LockChunksParams(p)); err != nil {
					return err
				}
				fixed, err = q.RepairChunkRefs(ctx, p)
				return err
			})
			if err != nil {
				return err
			}
			d.Repaired += fixed
			if fixed == 0 || len(rows) < int(batch) { // nothing changed (a race fixed them), or the last page
				break
			}
		}
		var err error
		d.MissingRows, err = db.New(g.Pool).MissingChunkRows(ctx)
		return err
	})
	if err == nil {
		metrics.GCDriftRepaired.Add(float64(d.Repaired))
		metrics.GCDriftLast.Set(float64(d.Found))
		metrics.GCMissingRows.Set(float64(d.MissingRows))
	}
	return d, err
}

// Orphans deletes objects older than the orphan age that have no chunks row (abandoned uploads, deleted accounts).
// Keys that do not look like {namespace_id}/{hash[0:2]}/{hash} are left alone.
//
// It walks the bucket in pages of Batch keys, checking each page against the table in one query, and saves the last
// key it handled in gc_cursors. A run stops after OrphanPages pages and the next one resumes there, so a pass over a
// huge bucket is spread across runs; at the end of the bucket the cursor resets and the next run starts a new pass.
func (g *GC) Orphans(ctx context.Context) (int64, error) {
	var deleted int64
	_, err := g.locked(ctx, func() error {
		cutoff := g.now().Add(-orDefault(g.OrphanAge, 48*time.Hour))
		page := int(orDefault(g.Batch, 500))
		q := db.New(g.Pool)
		after, err := q.GetGCCursor(ctx, "orphans")
		if err != nil {
			return err
		}
		for range orDefault(g.OrphanPages, 1000) {
			objs, err := g.Blob.ListPage(ctx, after, page)
			if err != nil {
				return err
			}
			n, err := g.sweepOrphanPage(ctx, objs, cutoff)
			deleted += n
			if err != nil {
				return err
			}
			if len(objs) > 0 {
				after = objs[len(objs)-1].Key
			}
			if len(objs) < page { // end of the bucket: start over next time
				after = ""
			}
			if err := q.SetGCCursor(ctx, db.SetGCCursorParams{Name: "orphans", Position: after}); err != nil {
				return err
			}
			if after == "" {
				return nil
			}
		}
		return nil
	})
	return deleted, err
}

// sweepOrphanPage deletes the old objects of one listing page that have no chunks row.
func (g *GC) sweepOrphanPage(ctx context.Context, objs []storage.Listed, cutoff time.Time) (int64, error) {
	var keys []storage.Listed
	p := db.StoredChunkKeysParams{}
	for _, o := range objs {
		ns, hash, ok := parseKey(o.Key)
		if !ok || !o.LastModified.Before(cutoff) {
			continue
		}
		keys = append(keys, o)
		p.Namespaces = append(p.Namespaces, ns)
		p.Hashes = append(p.Hashes, hash)
	}
	if len(keys) == 0 {
		return 0, nil
	}
	have, err := db.New(g.Pool).StoredChunkKeys(ctx, p)
	if err != nil {
		return 0, err
	}
	stored := map[string]bool{}
	for _, h := range have {
		stored[storage.Key(uuidString(h.NamespaceID), h.Hash)] = true
	}
	var deleted int64
	for _, k := range keys {
		if stored[k.Key] {
			continue
		}
		if err := g.Blob.Delete(ctx, k.Key); err != nil {
			g.Log.WarnContext(ctx, "gc: orphan delete failed", "key", k.Key, "err", err)
			continue
		}
		deleted++
		metrics.GCOrphansDeleted.Inc()
	}
	return deleted, nil
}

// parseKey splits a chunk object key; ok is false for anything else.
func parseKey(key string) (ns pgtype.UUID, hash string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 3 || len(parts[2]) < 2 || parts[1] != parts[2][:2] {
		return ns, "", false
	}
	if ns.Scan(parts[0]) != nil {
		return ns, "", false
	}
	return ns, parts[2], true
}

func uuidString(u pgtype.UUID) string {
	v, _ := u.Value()
	s, _ := v.(string)
	return s
}

// ScrubResult counts what one scrub run found.
type ScrubResult struct{ Checked, Corrupt, Missing int }

// Scrub re-reads the next ScrubSample live chunks after its saved cursor (primary-key order, so no table sort),
// decodes them and checks their BLAKE3 hash and size. Corrupt and
// missing chunks are logged (by namespace and hash, never by file) and counted in scrub_chunks_total.
func (g *GC) Scrub(ctx context.Context) (ScrubResult, error) {
	var r ScrubResult
	_, err := g.locked(ctx, func() error {
		q := db.New(g.Pool)
		sample := orDefault(g.ScrubSample, 500)
		pos, err := q.GetGCCursor(ctx, "scrub")
		if err != nil {
			return err
		}
		var after db.ScrubBatchParams
		after.AfterNamespace.Valid, after.Sample = true, sample
		if ns, hash, ok := strings.Cut(pos, "/"); ok && after.AfterNamespace.Scan(ns) == nil {
			after.AfterHash = hash
		}
		rows, err := q.ScrubBatch(ctx, after)
		if err != nil {
			return err
		}
		next := "" // a short batch means the end of the table: the next run starts over
		if len(rows) == int(sample) {
			last := rows[len(rows)-1]
			next = uuidString(last.NamespaceID) + "/" + last.Hash
		}
		if err := q.SetGCCursor(ctx, db.SetGCCursorParams{Name: "scrub", Position: next}); err != nil {
			return err
		}
		for _, c := range rows {
			res, err := g.verify(ctx, c)
			if err != nil {
				return err
			}
			r.Checked++
			switch res {
			case "corrupt":
				r.Corrupt++
			case "missing":
				r.Missing++
			}
			metrics.ScrubbedChunks.WithLabelValues(res).Inc()
			if res != "ok" {
				g.Log.ErrorContext(ctx, "scrub: chunk "+res, "namespace_id", uuidString(c.NamespaceID), "chunk", c.Hash)
			}
		}
		return nil
	})
	return r, err
}

// verify returns ok, corrupt or missing; an error means the store could not be read at all.
func (g *GC) verify(ctx context.Context, c db.ScrubBatchRow) (string, error) {
	body, _, err := g.Blob.Get(ctx, c.StorageKey)
	if errors.Is(err, storage.ErrNotFound) {
		return "missing", nil
	}
	if err != nil {
		return "", fmt.Errorf("scrub read: %w", err)
	}
	defer func() { _ = body.Close() }()
	stored, err := io.ReadAll(io.LimitReader(body, 8<<20))
	if err != nil {
		return "", fmt.Errorf("scrub read: %w", err)
	}
	plain, err := compress.Decode(stored, c.Encoding)
	if err != nil || int64(len(plain)) != c.Size || hashing.Sum(plain).String() != c.Hash {
		return "corrupt", nil
	}
	return "ok", nil
}
