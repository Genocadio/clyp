// Command worker runs Clyp background cleanup and expiration jobs.
//
// The worker can run in the same process as the API during early development,
// but it keeps a separate entry point so it can be deployed independently.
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

	"clyp.app/backend/internal/config"
	dbpkg "clyp.app/backend/internal/db"
	postgresdb "clyp.app/backend/internal/db/postgres"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/expiration"
	"clyp.app/backend/internal/http/handlers"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/metrics"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
	storagefactory "clyp.app/backend/internal/storage/factory"
)

func main() {
	if err := run(); err != nil {
		slog.Error("worker exited", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	store, err := openStore(cfg)
	if err != nil {
		return err
	}
	defer func() {
		if err := store.Close(); err != nil {
			logger.Error("close database", "error", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	storageCtx, cancelStorage := context.WithTimeout(context.Background(), 15*time.Second)
	objectStorage, err := storagefactory.Open(storageCtx, cfg.Storage, cfg.Store.DataDir)
	cancelStorage()
	if err != nil {
		return err
	}

	// The worker purges through the shares service so a retried deletion takes
	// exactly the same path as a creator-requested one.
	shareService := shares.NewService(store, shares.Limits{
		DefaultLifetime: cfg.Limits.DefaultShareLifetime,
		MaxLifetime:     cfg.Limits.MaxShareLifetime,
		UploadWindow:    cfg.Limits.UploadWindow,
	}, nil, shares.WithObjectStorage(objectStorage))

	runner := expiration.NewRunner(store, nil,
		expiration.WithObjectStorage(objectStorage),
		expiration.WithPurger(shareService),
	)

	metricRegistry := metrics.New()
	var observabilityServer *http.Server
	var serverErrors chan error
	if cfg.Worker.HTTPAddr != "" {
		// net/http's ServeMux does not expose the matched pattern, so each route
		// declares its own label. The label set stays fixed: an unknown path is
		// reported as "unmatched" and never by its raw URL.
		mux := http.NewServeMux()
		mux.Handle("/healthz", middleware.Route("/healthz", handlers.Health()))
		mux.Handle("/readyz", middleware.Route("/readyz", handlers.Ready(logger, 0,
			handlers.Check{Name: "database", Probe: store.Ping},
			handlers.Check{Name: "storage", Probe: func(ctx context.Context) error {
				return storage.CheckHealth(ctx, objectStorage)
			}},
		)))
		mux.Handle("/metrics", middleware.Route("/metrics", metricRegistry.Handler()))
		observabilityServer = &http.Server{
			Addr:              cfg.Worker.HTTPAddr,
			Handler:           middleware.RequestMetrics(metricRegistry)(mux),
			ReadHeaderTimeout: 10 * time.Second,
		}
		serverErrors = make(chan error, 1)
		go func() {
			logger.Info("worker observability listening", "addr", cfg.Worker.HTTPAddr)
			if err := observabilityServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serverErrors <- err
			}
		}()
	}

	logger.Info("worker started", "mode", cfg.Mode, "cleanup_interval", cfg.CleanupInterval)

	// Sweep immediately so a restart does not wait a whole interval to catch up.
	sweep(ctx, logger, runner, metricRegistry)

	ticker := time.NewTicker(cfg.CleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case err := <-serverErrors:
			return fmt.Errorf("worker observability server: %w", err)
		case <-ctx.Done():
			logger.Info("worker shutting down")
			if observabilityServer != nil {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.HTTP.ShutdownTimeout)
				defer cancel()
				if err := observabilityServer.Shutdown(shutdownCtx); err != nil {
					return fmt.Errorf("shut down worker observability server: %w", err)
				}
			}
			return nil
		case <-ticker.C:
			sweep(ctx, logger, runner, metricRegistry)
		}
	}
}

func sweep(ctx context.Context, logger *slog.Logger, runner *expiration.Runner, metricRegistry *metrics.Registry) {
	started := time.Now()
	stats, err := runner.Run(ctx)
	metricRegistry.ObserveSweep(time.Since(started), err, map[string]int{
		"expired_shares":           stats.ExpiredShares,
		"cancelled_pending_shares": stats.CancelledPendingShares,
		"expired_requests":         stats.ExpiredRequests,
		"expired_leases":           stats.ExpiredLeases,
		"aborted_uploads":          stats.AbortedUploads,
		"deleted_codes":            stats.DeletedCodes,
		"purged_expired_shares":    stats.PurgedExpiredShares,
		"retried_deletions":        stats.RetriedDeletions,
		"deleted_objects":          stats.DeletedObjects,
		"deleted_transfer_tickets": stats.DeletedTransferTickets,
	})
	if err != nil {
		logger.Error("cleanup sweep failed", "error", err, "stats", stats)
		return
	}
	if stats != (expiration.Stats{}) {
		logger.Info("cleanup sweep complete",
			"expired_shares", stats.ExpiredShares,
			"cancelled_pending_shares", stats.CancelledPendingShares,
			"expired_requests", stats.ExpiredRequests,
			"expired_leases", stats.ExpiredLeases,
			"aborted_uploads", stats.AbortedUploads,
			"deleted_codes", stats.DeletedCodes,
			"purged_expired_shares", stats.PurgedExpiredShares,
			"retried_deletions", stats.RetriedDeletions,
			"deleted_objects", stats.DeletedObjects,
			"deleted_transfer_tickets", stats.DeletedTransferTickets,
		)
	}
}

func openStore(cfg config.Config) (dbpkg.Store, error) {
	if cfg.Mode == config.ModeCloud {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return postgresdb.Open(ctx, cfg.Store.DatabaseURL)
	}
	return sqlitedb.Open(cfg.Store.DatabaseURL)
}
