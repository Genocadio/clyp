// Command clyp runs the Clyp HTTP server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/config"
	dbpkg "clyp.app/backend/internal/db"
	postgresdb "clyp.app/backend/internal/db/postgres"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/http/handlers"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/http/routes"
	"clyp.app/backend/internal/metrics"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
	storagefactory "clyp.app/backend/internal/storage/factory"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

func main() {
	if err := run(); err != nil {
		slog.Error("clyp exited", "error", err)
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

	storageCtx, cancelStorage := context.WithTimeout(context.Background(), 15*time.Second)
	objectStorage, err := storagefactory.Open(storageCtx, cfg.Storage, cfg.Store.DataDir)
	cancelStorage()
	if err != nil {
		return err
	}

	shareService := shares.NewService(store, shares.Limits{
		DefaultLifetime: cfg.Limits.DefaultShareLifetime,
		MaxLifetime:     cfg.Limits.MaxShareLifetime,
		UploadWindow:    cfg.Limits.UploadWindow,
		PINParams:       access.DefaultPINParams(),
	}, nil, shares.WithObjectStorage(objectStorage))

	uploadService := uploadservice.NewService(store, objectStorage, uploadservice.Limits{
		DefaultLifetime:      cfg.Limits.DefaultShareLifetime,
		MaxLifetime:          cfg.Limits.MaxShareLifetime,
		MaxFileSize:          cfg.Limits.MaxFileSize,
		MaxShareSize:         cfg.Limits.MaxShareSize,
		MaxFilesPerShare:     cfg.Limits.MaxFilesPerShare,
		MaxConcurrentUploads: cfg.Limits.MaxConcurrentUploads,
	}, nil)

	codeManager, err := access.NewCodeManager(cfg.Limits.CodeLength, cfg.Security.CodeKeyVersion, cfg.Security.CodeKeys)
	if err != nil {
		return err
	}

	// Throttling is per process and short-lived by design; durable access state
	// stays in the database.
	limiter := abuse.NewLimiter(nil)
	throttle := middleware.NewThrottle(limiter, cfg.RateLimits.TrustProxy)
	perMinute := func(limit int) abuse.Policy { return abuse.Policy{Limit: limit, Window: time.Minute} }

	accessService := accessservice.NewService(store, codeManager, accessservice.Limits{
		CodeLifetime:       cfg.Limits.CodeDiscoveryLifetime,
		PendingLifetime:    cfg.Limits.PendingAccessLifetime,
		CapabilityLifetime: cfg.Limits.RecipientCapabilityLifetime,
		CodeAttempts: abuse.Policy{
			Limit:  cfg.RateLimits.PerCode,
			Window: cfg.Limits.CodeDiscoveryLifetime,
		},
		PINDelay: abuse.Delay{
			After: cfg.RateLimits.PINFailures,
			Base:  cfg.RateLimits.PINBaseDelay,
			Max:   cfg.RateLimits.PINMaxDelay,
		},
	}, nil, accessservice.WithLimiter(limiter))

	downloadService := downloadservice.NewService(store, objectStorage, downloadservice.Limits{
		MaxConcurrent: cfg.Limits.MaxConcurrentDownloads,
		LeaseLifetime: cfg.Limits.DownloadLeaseLifetime,
	}, nil)

	metricRegistry := metrics.New()
	handler := routes.New(routes.Deps{
		Logger: logger,
		Health: handlers.Health(),
		Ready: handlers.Ready(logger, 0,
			handlers.Check{Name: "database", Probe: store.Ping},
			handlers.Check{Name: "storage", Probe: func(ctx context.Context) error {
				return storage.CheckHealth(ctx, objectStorage)
			}},
		),
		Metrics:     metricRegistry.Handler().ServeHTTP,
		Instrument:  middleware.RequestMetrics(metricRegistry),
		CreateShare: handlers.CreateShare(shareService),
		ManagementAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireManagement(shareService, permission)
		},
		GetShare:    handlers.GetShare(shareService),
		CloseShare:  handlers.CloseShare(shareService),
		RevokeShare: handlers.RevokeShare(shareService),
		ExtendShare: handlers.ExtendShare(shareService),
		UpdateShare: handlers.UpdateShare(shareService),
		DeleteShare: handlers.DeleteShare(shareService),

		ListShareItems: handlers.ListShareItems(shareService),
		CreateTextItem: handlers.CreateTextItem(uploadService),
		UploadAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireUpload(shareService, uploadService, permission)
		},
		CreateUpload:     handlers.CreateUpload(uploadService),
		GetUpload:        handlers.GetUpload(),
		WriteUploadChunk: handlers.WriteUploadChunk(uploadService),
		CompleteUpload:   handlers.CompleteUpload(uploadService),
		AbortUpload:      handlers.AbortUpload(uploadService),

		IssueAccessCode:      handlers.IssueAccessCode(accessService),
		ResolveAccessCode:    handlers.ResolveAccessCode(accessService),
		CreateAccessRequest:  handlers.CreateAccessRequest(accessService),
		ApproveAccessRequest: handlers.ApproveAccessRequest(accessService),
		RejectAccessRequest:  handlers.RejectAccessRequest(accessService),
		ClaimAccess:          handlers.ClaimAccess(accessService),

		ResolveThrottle: throttle.PerIP("access.resolve", perMinute(cfg.RateLimits.ResolvePerMinute)),
		RequestThrottle: throttle.PerIP("access.requests", perMinute(cfg.RateLimits.RequestsPerMinute)),
		ClaimThrottle:   throttle.PerIP("access.claim", perMinute(cfg.RateLimits.ClaimsPerMinute)),

		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireRecipient(shareService, permission)
		},
		ClaimDownload:    handlers.ClaimDownload(downloadService),
		GetDownload:      handlers.GetDownload(downloadService),
		CompleteDownload: handlers.CompleteDownload(downloadService),
		ReleaseDownload:  handlers.ReleaseDownload(downloadService),
	})

	server := &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.HTTP.Addr, "mode", cfg.Mode)
		errCh <- server.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.HTTP.ShutdownTimeout)
	defer cancel()

	logger.Info("shutting down http server")
	return server.Shutdown(shutdownCtx)
}

func openStore(cfg config.Config) (dbpkg.Store, error) {
	if cfg.Mode == config.ModeCloud {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return postgresdb.Open(ctx, cfg.Store.DatabaseURL)
	}
	return sqlitedb.Open(cfg.Store.DatabaseURL)
}
