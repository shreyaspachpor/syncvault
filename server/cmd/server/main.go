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
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/config"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/devices"
	"github.com/shreyaspachpor/syncvault/server/internal/httpapi"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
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
	s3c := storage.NewS3(cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey)

	h, err := newHandler(log, pool, vk, cfg, map[string]httpapi.Check{
		"postgres": pool.Ping,
		"valkey":   vk.Ping,
		"storage": func(ctx context.Context) error {
			_, err := s3c.ListBuckets(ctx, &s3.ListBucketsInput{})
			return err
		},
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
func newHandler(log *slog.Logger, pool *pgxpool.Pool, vk *realtime.Valkey, cfg config.Config, checks map[string]httpapi.Check) (http.Handler, error) {
	wa, err := auth.NewWebAuthn(cfg.WebOrigin)
	if err != nil {
		return nil, err
	}
	tokens := auth.NewTokens(cfg.JWTSecret)
	opts := connect.WithHandlerOptions(
		connect.WithInterceptors(auth.NewInterceptor(tokens, db.New(pool), log)),
		connect.WithReadMaxBytes(1<<20),
	)
	authPath, authH := syncvaultv1connect.NewAuthServiceHandler(auth.NewService(pool, tokens, wa, vk, log, cfg.LoginRateLimit), opts)
	devPath, devH := syncvaultv1connect.NewDeviceServiceHandler(devices.NewService(pool, tokens, log), opts)
	return httpapi.NewRouter(log, checks, map[string]http.Handler{authPath: authH, devPath: devH}), nil
}
