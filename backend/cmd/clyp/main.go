// Command clyp runs the Clyp HTTP server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/cli"
	"clyp.app/backend/internal/config"
	dbpkg "clyp.app/backend/internal/db"
	postgresdb "clyp.app/backend/internal/db/postgres"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/http/handlers"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/http/routes"
	"clyp.app/backend/internal/metrics"
	"clyp.app/backend/internal/nearby"
	"clyp.app/backend/internal/rooms"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/signaling"
	"clyp.app/backend/internal/storage"
	storagefactory "clyp.app/backend/internal/storage/factory"
	"clyp.app/backend/internal/storage/pglock"
	transferservice "clyp.app/backend/internal/transfers"
	"clyp.app/backend/internal/turn"
	uploadservice "clyp.app/backend/internal/uploads/service"
	webassets "clyp.app/backend/internal/web"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "send":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := cli.RunSend(ctx, os.Args[2:], os.Stdout, os.Stderr, nil); err != nil {
				fmt.Fprintf(os.Stderr, "clyp send: %v\n", err)
				os.Exit(1)
			}
			return
		case "get":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := cli.RunGet(ctx, os.Args[2:], os.Stdout, os.Stderr, nil); err != nil {
				fmt.Fprintf(os.Stderr, "clyp get: %v\n", err)
				os.Exit(1)
			}
			return
		case "serve":
			// Fall through to run the HTTP server.
		case "help", "-h", "--help":
			fmt.Fprintln(os.Stdout, "Usage: clyp [serve | send | get]")
			fmt.Fprintln(os.Stdout, "")
			fmt.Fprintln(os.Stdout, "Commands:")
			fmt.Fprintln(os.Stdout, "  serve            Run the Clyp HTTP/WebSocket server (default when omitted)")
			fmt.Fprintln(os.Stdout, "  send [flags] ... Upload files/notes (end-to-end encrypted by default)")
			fmt.Fprintln(os.Stdout, "  get  [flags] ... Download and decrypt a share from URL or access code")
			return
		}
	}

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
	webDir := os.Getenv("CLYP_WEB_DIR")
	if webDir == "" {
		webDir = "/app/web"
	}
	webHandler, err := webassets.NewDir(webDir)
	if err != nil {
		return err
	}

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
	var storageOptions []storagefactory.Option
	if cfg.Mode == config.ModeCloud {
		locker, err := pglock.New(storageCtx, cfg.Store.DatabaseURL)
		if err != nil {
			cancelStorage()
			return err
		}
		defer locker.Close()
		storageOptions = append(storageOptions, storagefactory.WithKeyLocker(locker))
	}
	objectStorage, err := storagefactory.Open(storageCtx, cfg.Storage, cfg.Store.DataDir, storageOptions...)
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
		DefaultLifetime:       cfg.Limits.DefaultShareLifetime,
		MaxLifetime:           cfg.Limits.MaxShareLifetime,
		MaxFileSize:           cfg.Limits.MaxFileSize,
		MaxShareSize:          cfg.Limits.MaxShareSize,
		MaxFilesPerShare:      cfg.Limits.MaxFilesPerShare,
		MaxConcurrentUploads:  cfg.Limits.MaxConcurrentUploads,
		FallbackStartLifetime: cfg.Limits.FallbackStartLifetime,
	}, nil)

	codeManager, err := access.NewCodeManager(cfg.Limits.CodeLength, cfg.Security.CodeKeyVersion, cfg.Security.CodeKeys)
	if err != nil {
		return err
	}

	// In cloud mode the attempt budgets live in PostgreSQL so every API
	// instance shares them and a restart does not clear them. Local mode keeps
	// them in memory because it runs as one process.
	var limiter abuse.AttemptLimiter = abuse.NewLimiter(nil)
	if cfg.Mode == config.ModeCloud {
		limiterCtx, cancelLimiter := context.WithTimeout(context.Background(), 15*time.Second)
		sharedLimiter, err := abuse.NewPostgresLimiter(limiterCtx, cfg.Store.DatabaseURL, nil)
		cancelLimiter()
		if err != nil {
			return err
		}
		defer sharedLimiter.Close()
		limiter = sharedLimiter
	}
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
	signalHub := signaling.NewHubWithLimits(nil, signaling.Limits{
		SessionLifetime:  cfg.Limits.TransferSessionLifetime,
		TicketLifetime:   cfg.Limits.TransferTicketLifetime,
		MaxSessionsPerIP: cfg.Limits.MaxSessionsPerIP,
	})
	if cfg.Mode == config.ModeCloud {
		brokerCtx, cancelBroker := context.WithTimeout(context.Background(), 15*time.Second)
		broker, err := signaling.NewPostgresBroker(brokerCtx, cfg.Store.DatabaseURL)
		cancelBroker()
		if err != nil {
			return err
		}
		defer func() {
			if err := broker.Close(); err != nil {
				logger.Error("close signaling broker", "error", err)
			}
		}()
		if err := signalHub.SetBroker(broker); err != nil {
			return err
		}
	}
	transferService := transferservice.NewService(store, transferservice.Limits{
		MaxFileSize:      cfg.Limits.MaxFileSize,
		MaxShareSize:     cfg.Limits.MaxShareSize,
		MaxFilesPerShare: cfg.Limits.MaxFilesPerShare,
	}, nil, downloadService)
	// A new session and its sender ticket are inserted in one transaction, so a
	// failed ticket insert cannot leave a pending session behind.
	signalHub.SetSessionCreator(transferService.CreateSessionWithSenderTicket)
	signalHub.SetSessionPersister(transferService.SaveSession)
	signalHub.SetTicketStore(
		transferService.PersistTicket,
		func(ctx context.Context, transferID string, hash [32]byte, now time.Time) (string, string, string, string, string, [32]byte, error) {
			capabilityID, shareID, role, kind, permission, tokenHash, err := transferService.ConsumeTicket(ctx, transferID, hash, now)
			if err != nil {
				if errors.Is(err, transferservice.ErrTicketNotFound) ||
					errors.Is(err, transferservice.ErrTicketExpired) ||
					errors.Is(err, shares.ErrUnauthenticated) {
					return "", "", "", "", "", [32]byte{}, signaling.ErrUnauthenticated
				}
				return "", "", "", "", "", [32]byte{}, err
			}
			return capabilityID, shareID, role, kind, permission, tokenHash, nil
		},
	)
	restoreCtx, cancelRestore := context.WithTimeout(context.Background(), 15*time.Second)
	restoredTransfers, err := transferService.LoadSessions(restoreCtx)
	cancelRestore()
	if err != nil {
		return fmt.Errorf("restore transfer sessions: %w", err)
	}
	if err := signalHub.RestoreSessions(restoredTransfers); err != nil {
		return fmt.Errorf("restore signaling hub: %w", err)
	}
	turnIssuer := turn.NewIssuer(turn.Config{
		STUNURLs:           cfg.TURN.STUNURLs,
		TURNURLs:           cfg.TURN.TURNURLs,
		SharedSecret:       cfg.TURN.SharedSecret,
		CredentialLifetime: cfg.TURN.CredentialLifetime,
	}, nil)
	transferHandlers := handlers.NewTransferHandlers(signalHub, shareService, transferService, turnIssuer, downloadService, uploadService)
	roomHub := rooms.NewHub(nil, rooms.WithCodeInUse(accessService.CodeInUse))
	accessService.SetCodeReserved(roomHub.IsCodeReserved)
	roomHandlers := handlers.NewRoomHandlers(roomHub, turnIssuer, accessService)
	nearbyHub := nearby.NewHub(cfg.RateLimits.TrustProxy, nearby.WithLocalMode(cfg.Mode == config.ModeLocal))
	defer nearbyHub.Close()
	if cfg.Mode == config.ModeCloud {
		nearbyCtx, cancelNearby := context.WithTimeout(context.Background(), 15*time.Second)
		nearbyBroker, err := nearby.NewPostgresBroker(nearbyCtx, cfg.Store.DatabaseURL)
		cancelNearby()
		if err != nil {
			return err
		}
		defer func() {
			if err := nearbyBroker.Close(); err != nil {
				logger.Error("close nearby broker", "error", err)
			}
		}()
		if err := nearbyHub.SetBroker(nearbyBroker); err != nil {
			return err
		}
	}

	metricRegistry := metrics.New()
	var storageProxy http.Handler
	if cfg.Storage.Driver == "s3" {
		storageProxy, err = handlers.NewStorageProxy(cfg.Storage.S3Endpoint)
		if err != nil {
			return err
		}
	}
	handler := routes.New(routes.Deps{
		Logger:       logger,
		Web:          webHandler,
		StorageProxy: storageProxy,
		Health:       handlers.Health(),
		Ready: handlers.Ready(logger, 0,
			handlers.Check{Name: "database", Probe: store.Ping},
			handlers.Check{Name: "storage", Probe: func(ctx context.Context) error {
				return storage.CheckHealth(ctx, objectStorage)
			}},
		),
		Metrics:     metricRegistry.Handler().ServeHTTP,
		Instrument:  middleware.RequestMetrics(metricRegistry),
		CreateShare:         handlers.CreateShare(shareService),
		CreateShareThrottle: throttle.PerIP("shares.create", perMinute(cfg.RateLimits.ShareCreatesPerMinute)),
		ManagementAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireManagement(shareService, permission)
		},
		GetShare:           handlers.GetShare(shareService),
		CloseShare:         handlers.CloseShare(shareService),
		RevokeShare:        handlers.RevokeShare(shareService),
		ExtendShare:        handlers.ExtendShare(shareService),
		UpdateShare:        handlers.UpdateShare(shareService),
		DeleteShare:        handlers.DeleteShare(shareService),
		IssueShareRecovery: handlers.IssueShareRecovery(shareService),
		DetachShare:        handlers.DetachShare(shareService),

		ListShareItems:  handlers.ListShareItems(shareService),
		DeleteShareItem: handlers.DeleteShareItem(shareService),
		CreateTextItem:  handlers.CreateTextItem(uploadService),
		UploadAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireUpload(shareService, uploadService, permission)
		},
		CreateUpload:     handlers.CreateUpload(uploadService),
		ListUploads:      handlers.ListUploads(uploadService),
		GetUpload:        handlers.GetUpload(),
		WriteUploadChunk: handlers.WriteUploadChunk(uploadService),
		CompleteUpload:   handlers.CompleteUpload(uploadService),
		AbortUpload:      handlers.AbortUpload(uploadService),

		IssueAccessCode:        handlers.IssueAccessCode(accessService),
		BindRoomLinkCode:       roomHandlers.BindLink,
		ResolveAccessCode:      handlers.ResolveAccessCode(accessService),
		CreateAccessRequest:    handlers.CreateAccessRequest(accessService),
		ListAccessRequests:     handlers.ListAccessRequests(accessService),
		GetAccessRequestStatus: handlers.GetAccessRequestStatus(accessService),
		ApproveAccessRequest:   handlers.ApproveAccessRequest(accessService),
		RejectAccessRequest:    handlers.RejectAccessRequest(accessService),
		ClaimAccess:            handlers.ClaimAccess(accessService),

		ResolveThrottle: throttle.PerIP("access.resolve", perMinute(cfg.RateLimits.ResolvePerMinute)),
		RequestThrottle: throttle.PerIP("access.requests", perMinute(cfg.RateLimits.RequestsPerMinute)),
		ClaimThrottle:   throttle.PerIP("access.claim", perMinute(cfg.RateLimits.ClaimsPerMinute)),

		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireRecipient(shareService, permission)
		},
		ClaimDownload:      handlers.ClaimDownload(downloadService),
		ListRecipientItems: handlers.ListRecipientItems(shareService),
		GetDownload:        handlers.GetDownload(downloadService),
		CompleteDownload:   handlers.CompleteDownload(downloadService),
		ReleaseDownload:    handlers.ReleaseDownload(downloadService),

		CreateTransfer:              transferHandlers.Create,
		CreateTransferThrottle:      throttle.PerIP("transfers.create", perMinute(cfg.RateLimits.TransferCreatesPerMinute)),
		StartFallbackUpload:         transferHandlers.StartFallback,
		SenderTransferTicket:        transferHandlers.SenderTicket,
		SenderICECredentials:        transferHandlers.ICECredentials,
		ListRecipientJoinRequests:   transferHandlers.ListRecipientJoinRequests,
		ApproveRecipientJoin:        transferHandlers.ApproveRecipientJoin,
		RejectRecipientJoin:         transferHandlers.RejectRecipientJoin,
		RequestRecipientJoin:        transferHandlers.RequestRecipientJoin,
		RequestTransferJoinThrottle: throttle.PerIP("transfers.join", perMinute(cfg.RateLimits.TransferJoinsPerMinute)),
		RecipientTransferTicket:     transferHandlers.RecipientTicket,
		RecipientICECredentials:     transferHandlers.ICECredentials,
		CompleteTransfer:            transferHandlers.Complete,
		CancelTransfer:              transferHandlers.Cancel,
		SignalTransfer:              transferHandlers.Signal,

		CreateRoom:              roomHandlers.Create,
		ActivateRoom:            roomHandlers.Activate,
		UpgradeRoom:             roomHandlers.Upgrade,
		SetRoomPIN:              roomHandlers.SetPIN,
		ReleaseRoomReservation:  roomHandlers.ReleaseReservation,
		CloseRoom:               roomHandlers.Close,
		LeaveRoom:               roomHandlers.Leave,
		CreateRoomThrottle:      throttle.PerIP("rooms.create", perMinute(cfg.RateLimits.RoomCreatesPerMinute)),
		RequestRoomJoin:         roomHandlers.RequestJoin,
		RequestRoomJoinThrottle: throttle.PerIP("rooms.join", perMinute(cfg.RateLimits.RoomJoinsPerMinute)),
		RoomJoinStatus:          roomHandlers.JoinStatus,
		RoomJoinEvents:          roomHandlers.JoinEvents,
		RoomPendingEvents:       roomHandlers.PendingEvents,
		RequestRoomRejoin:       roomHandlers.RequestRejoin,
		ListRoomJoins:           roomHandlers.ListPending,
		ApproveRoomJoin:         roomHandlers.DecideJoin(true),
		RejectRoomJoin:          roomHandlers.DecideJoin(false),
		ListRoomParticipants:    roomHandlers.Participants,
		RemoveRoomParticipant:   roomHandlers.RemoveParticipant,
		RoomTicket:              roomHandlers.Ticket,
		RoomICEServers:          roomHandlers.ICECredentials,
		SignalRoom:              roomHandlers.Signal,
		RelayRoomUpload:         roomHandlers.RelayUpload,
		RelayRoomDownload:       roomHandlers.RelayDownload,
		RelayRoomStatus:         roomHandlers.RelayStatus,
		NearbyWS:                nearbyHub.ServeWS,
	})

	// Deadlines bound how long one client can hold a connection, so a slow or
	// stalled peer cannot exhaust the server. WebSocket transfers are upgraded
	// and use their own read and write deadlines after the handshake.
	lanSrv, err := prepareLAN(cfg, logger)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr:              cfg.HTTP.Addr,
		TLSConfig:         lanSrv.tlsConfig,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.HTTP.ReadTimeout,
		WriteTimeout:      cfg.HTTP.WriteTimeout,
		IdleTimeout:       cfg.HTTP.IdleTimeout,
		MaxHeaderBytes:    cfg.HTTP.MaxHeaderBytes,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Listen before announcing LAN URLs, so a port in use fails first.
	listener, err := net.Listen("tcp", cfg.HTTP.Addr)
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.HTTP.Addr, "mode", cfg.Mode, "scheme", lanSrv.scheme)
		errCh <- lanSrv.serve(server, listener)
	}()
	waitLAN := startLAN(ctx, cfg, lanSrv, logger)
	// Cancel first so the mDNS goodbye is sent, then give it a moment to leave.
	defer func() {
		stop()
		waitLAN()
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
