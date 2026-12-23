// Command server runs the SyncVault API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/account"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/changes"
	"github.com/shreyaspachpor/syncvault/server/internal/config"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/devices"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/gc"
	"github.com/shreyaspachpor/syncvault/server/internal/httpapi"
	"github.com/shreyaspachpor/syncvault/server/internal/keys"
	"github.com/shreyaspachpor/syncvault/server/internal/links"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/retention"
	"github.com/shreyaspachpor/syncvault/server/internal/sharing"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
	"github.com/shreyaspachpor/syncvault/server/internal/uploads"
	"github.com/shreyaspachpor/syncvault/server/migrations"
)

func main() {
	log := slog.New(httpapi.NewLogHandler(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(log); err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// The server cannot serve without its schema, so startup waits on Postgres here.
	if err := migrations.Up(ctx, pool); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	vk := realtime.NewValkey(cfg.ValkeyAddr)
	defer vk.Close()
	blob := storage.NewBlob(storage.NewS3(cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey),
		storage.NewS3(cfg.S3PublicEndpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey), cfg.S3Bucket)
	if err := blob.EnsureBucket(ctx); err != nil {
		return fmt.Errorf("storage bucket: %w", err)
	}

	h, err := newHandler(log, pool, vk, blob, cfg, map[string]httpapi.Check{
		"postgres": pool.Ping,
		"valkey":   vk.Ping,
		"storage":  blob.Ping,
	})
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: WatchChanges streams and chunk downloads are long-lived.
	}

	go retention.Run(ctx, pool, vk, log, cfg.RetentionInterval)
	// Keep GC_GRACE at or above the 24h upload-session lifetime, or a slow commit can race a sweep.
	(&gc.GC{Pool: pool, Blob: blob, Log: log, Grace: cfg.GCGrace, OrphanAge: cfg.GCOrphanAge, ScrubSample: cfg.ScrubSample, OrphanPages: cfg.GCOrphanPages}).Run(ctx, gc.Schedule{
		Sweep: cfg.GCSweepInterval, MarkSweep: cfg.GCMarkSweepInterval, Orphans: cfg.GCOrphanInterval, Scrub: cfg.ScrubInterval,
	})

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// newHandler wires the RPC services behind the auth interceptor; the integration tests use it too.
func newHandler(log *slog.Logger, pool *pgxpool.Pool, vk *realtime.Valkey, blob storage.Blob, cfg config.Config, checks map[string]httpapi.Check) (http.Handler, error) {
	wa, err := auth.NewWebAuthn(cfg.WebOrigin)
	if err != nil {
		return nil, err
	}
	tokens := auth.NewTokens(cfg.JWTSecret)
	interceptor := connect.WithInterceptors(metrics.Interceptor(), auth.NewInterceptor(tokens, db.New(pool), log))
	opts := connect.WithHandlerOptions(interceptor, connect.WithReadMaxBytes(1<<20))
	// A 50 GiB file is up to ~205k chunk refs (all but the last chunk are at least 256 KiB).
	uploadOpts := connect.WithHandlerOptions(interceptor, connect.WithReadMaxBytes(48<<20))
	authSvc := auth.NewService(pool, tokens, wa, vk, log, cfg.LoginRateLimit)
	if cfg.QuotaBytesDefault > 0 {
		authSvc.Quota = cfg.QuotaBytesDefault
	}
	authSvc.TrustedProxy, authSvc.MaxAccounts, authSvc.SignupLimitPerHour = cfg.TrustedProxy, cfg.MaxAccounts, cfg.SignupLimitPerHour
	authSvc.DemoEmail = cfg.DemoEmail
	authPath, authH := syncvaultv1connect.NewAuthServiceHandler(authSvc, opts)
	devPath, devH := syncvaultv1connect.NewDeviceServiceHandler(devices.NewService(pool, tokens, vk, log), opts)
	filePath, fileH := syncvaultv1connect.NewFileServiceHandler(files.NewService(pool, blob, vk, log), opts)
	upPath, upH := syncvaultv1connect.NewUploadServiceHandler(uploads.NewService(pool, blob, vk, log), uploadOpts)
	syncSvc := changes.NewService(pool, vk, realtime.NewHub(vk, log), log)
	if cfg.WatchHeartbeat > 0 {
		syncSvc.Heartbeat = cfg.WatchHeartbeat
	}
	syncPath, syncH := syncvaultv1connect.NewSyncServiceHandler(syncSvc, opts)
	keyPath, keyH := syncvaultv1connect.NewKeyServiceHandler(keys.NewService(pool, vk, log), opts)
	sharePath, shareH := syncvaultv1connect.NewShareServiceHandler(sharing.NewService(pool, blob, vk, log), opts)
	linkPath, linkH := syncvaultv1connect.NewLinkServiceHandler(links.NewService(pool, log), opts)
	acctPath, acctH := syncvaultv1connect.NewAccountServiceHandler(account.NewService(pool, authSvc, vk, log), opts)
	public := links.NewPublic(pool, blob, vk, log, cfg.JWTSecret, cfg.TrustedProxy, strings.HasPrefix(cfg.WebOrigin, "https://"))
	return httpapi.NewRouter(log, checks, map[string]http.Handler{
		authPath: authH, devPath: devH, filePath: fileH, upPath: upH, syncPath: syncH,
		sharePath: shareH, keyPath: keyH, linkPath: linkH, acctPath: acctH,
		"/s/": public, // public link pages (plain HTTP, no auth)
	}), nil
}
