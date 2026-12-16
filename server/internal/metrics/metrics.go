// Package metrics holds the server's Prometheus metrics and the /metrics handler. Labels are procedure names,
// result codes and job names only: never file names, paths, tokens or user data.
package metrics

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry is the server's registry; Handler serves it.
var Registry = prometheus.NewRegistry()

func counter(name, help string) prometheus.Counter {
	c := prometheus.NewCounter(prometheus.CounterOpts{Namespace: "syncvault", Name: name, Help: help})
	Registry.MustRegister(c)
	return c
}

func gauge(name, help string) prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "syncvault", Name: name, Help: help})
	Registry.MustRegister(g)
	return g
}

// The metrics from the spec's Observability list, plus the GC and scrubber signals.
var (
	RPCDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "syncvault", Name: "rpc_duration_seconds", Help: "Unary RPC latency by procedure and Connect code.",
		Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	}, []string{"procedure", "code"})
	BytesUploaded      = counter("bytes_uploaded_total", "Stored bytes of new chunks committed by uploads (clients PUT chunks straight to the store, so this is counted at commit).")
	BytesDownloaded    = counter("bytes_downloaded_total", "Bytes of chunks handed out for download: counted when a download plan is issued, and as streamed for public links.")
	CommitConflicts    = counter("commit_conflicts_total", "Uploads committed as a conflicted copy because the edit was stale or the name was taken.")
	QuotaRejections    = counter("quota_rejections_total", "Uploads and moves refused with QUOTA_EXCEEDED.")
	WatchStreams       = gauge("watch_streams_open", "Open WatchChanges streams on this instance.")
	GCDeletedChunks    = counter("gc_deleted_chunks_total", "Unreferenced chunks deleted after the grace period.")
	GCDeletedBytes     = counter("gc_deleted_bytes_total", "Stored bytes freed by deleting unreferenced chunks.")
	GCOrphansDeleted   = counter("gc_orphans_deleted_total", "Objects with no chunk row deleted by orphan cleanup.")
	GCDriftRepaired    = counter("gc_ref_drift_repaired_total", "Chunks whose ref_count the mark-and-sweep corrected.")
	GCDriftLast        = gauge("gc_ref_drift_last_run", "Chunks the latest mark-and-sweep found with a wrong ref_count (should be 0).")
	GCMissingRows      = gauge("gc_missing_chunk_rows", "Chunks referenced by a version but missing from the chunks table, at the latest mark-and-sweep (should be 0).")
	GCErrors           = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: "syncvault", Name: "gc_errors_total", Help: "Failed GC job runs, by job."}, []string{"job"})
	GCLastRun          = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: "syncvault", Name: "gc_last_success_timestamp_seconds", Help: "Unix time of a job's last successful run, by job."}, []string{"job"})
	ScrubbedChunks     = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: "syncvault", Name: "scrub_chunks_total", Help: "Chunks the scrubber read, by result: ok, corrupt or missing."}, []string{"result"})
	chunkStatsSnapshot atomic.Pointer[ChunkStats]
)

// ChunkStats are storage totals read from the chunks table.
type ChunkStats struct{ Chunks, UniqueBytes, StoredBytes, ReferencedBytes int64 }

func init() {
	Registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		RPCDuration, GCErrors, GCLastRun, ScrubbedChunks)
	desc := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc("syncvault_"+name, help, nil, nil)
	}
	Registry.MustRegister(funcs{
		{desc("chunks_stored", "Chunk rows (unique chunks per namespace)."), func(s ChunkStats) float64 { return float64(s.Chunks) }},
		{desc("dedup_ratio", "Referenced bytes / unique bytes: how much logical data each stored byte serves (1 = no dedup)."), func(s ChunkStats) float64 { return ratio(s.ReferencedBytes, s.UniqueBytes) }},
		{desc("compression_ratio", "Unique bytes / stored bytes after zstd (1 = nothing compressed)."), func(s ChunkStats) float64 { return ratio(s.UniqueBytes, s.StoredBytes) }},
		{desc("stored_bytes", "Bytes of chunk objects as stored."), func(s ChunkStats) float64 { return float64(s.StoredBytes) }},
	})
}

func ratio(a, b int64) float64 {
	if b == 0 {
		return 1
	}
	return float64(a) / float64(b)
}

// funcs exposes gauges derived from the latest ChunkStats snapshot.
type funcs []struct {
	desc *prometheus.Desc
	f    func(ChunkStats) float64
}

func (fs funcs) Describe(ch chan<- *prometheus.Desc) {
	for _, f := range fs {
		ch <- f.desc
	}
}

func (fs funcs) Collect(ch chan<- prometheus.Metric) {
	s := chunkStatsSnapshot.Load()
	if s == nil {
		return
	}
	for _, f := range fs {
		ch <- prometheus.MustNewConstMetric(f.desc, prometheus.GaugeValue, f.f(*s))
	}
}

// SetChunkStats publishes the latest storage totals.
func SetChunkStats(s ChunkStats) { chunkStatsSnapshot.Store(&s) }

// PollChunkStats refreshes the storage totals every interval until ctx is done; read does the query.
func PollChunkStats(ctx context.Context, every time.Duration, read func(context.Context) (ChunkStats, error)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if s, err := read(ctx); err == nil {
			SetChunkStats(s)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Handler serves /metrics.
func Handler() http.Handler { return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{}) }

// Interceptor records unary RPC latency by procedure and result code.
func Interceptor() connect.Interceptor { return interceptor{} }

type interceptor struct{}

func (interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		start := time.Now()
		res, err := next(ctx, req)
		code := "ok"
		if err != nil {
			code = connect.CodeOf(err).String()
		}
		RPCDuration.WithLabelValues(req.Spec().Procedure, code).Observe(time.Since(start).Seconds())
		return res, err
	}
}

func (interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// Streams (WatchChanges) are long-lived; they are counted by WatchStreams instead of timed.
func (interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}
