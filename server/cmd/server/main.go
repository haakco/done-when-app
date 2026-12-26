package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/haakco/done-when-app/server/internal/api"
	"github.com/haakco/done-when-app/server/internal/auth"
	"github.com/haakco/done-when-app/server/internal/config"
	"github.com/haakco/done-when-app/server/internal/items"
	"github.com/haakco/done-when-app/server/internal/realtime"
	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
	"github.com/haakco/done-when-app/server/migrations"
)

const (
	startupTimeout      = 15 * time.Second
	shutdownTimeout     = 10 * time.Second
	publishDrainTimeout = 5 * time.Second
	expireTimeout       = 30 * time.Second
	idleExpiryInterval  = 5 * time.Minute
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(os.Args[1:], logger); err != nil {
		logger.Error("server_exit", "err", err)
		os.Exit(1)
	}
}

func run(args []string, logger *slog.Logger) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	switch cmd {
	case "migrate":
		return runMigrate(cfg, logger)
	case "expire":
		return runExpire(cfg, logger)
	case "prune-anonymous-meetings":
		var subArgs []string
		if len(args) > 1 {
			subArgs = args[1:]
		}
		return runPruneAnonymousMeetings(cfg, subArgs, logger)
	case "serve":
		return runServe(cfg, logger)
	default:
		return fmt.Errorf("unknown subcommand %q (expected serve, migrate, expire, or prune-anonymous-meetings)", cmd)
	}
}

func runPruneAnonymousMeetings(cfg config.Config, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("prune-anonymous-meetings", flag.ContinueOnError)
	titlePrefix := fs.String("title-prefix", "", "delete anonymous link-owned meeting types and runs whose title starts with this prefix")
	olderThanRaw := fs.String("older-than", "", "optional minimum idle age (Go duration, e.g. 24h)")
	dryRun := fs.Bool("dry-run", false, "report matching records without deleting")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var olderThan *time.Duration
	if raw := strings.TrimSpace(*olderThanRaw); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return fmt.Errorf("invalid --older-than %q: %w", raw, err)
		}
		olderThan = &d
	}

	ctx, cancel := context.WithTimeout(context.Background(), expireTimeout)
	defer cancel()

	pool, err := store.OpenPool(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	res, err := store.New(pool).PruneAnonymousMeetings(ctx, time.Now().UTC(), store.PruneAnonymousMeetingsOptions{
		TitlePrefix: *titlePrefix,
		OlderThan:   olderThan,
		DryRun:      *dryRun,
	})
	if err != nil {
		return err
	}
	logger.Info("anonymous_meetings_pruned",
		"dry_run", *dryRun,
		"title_prefix", strings.TrimSpace(*titlePrefix),
		"deleted_types", res.DeletedTypes,
		"deleted_runs", res.DeletedRuns,
		"deleted_sessions", res.DeletedSessions,
	)
	return nil
}

func runExpire(cfg config.Config, logger *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), expireTimeout)
	defer cancel()

	pool, err := store.OpenPool(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	now := time.Now().UTC()
	itemSvc := items.NewService(items.NewStore(pool), nil, nil, nil)
	deleted, err := itemSvc.ExpireIdle(ctx, now)
	if err != nil {
		return err
	}
	pruned, err := itemSvc.PruneOldRuns(ctx, now)
	if err != nil {
		return err
	}
	expiredMeetings, err := store.New(pool).ExpireIdleAnonymousMeetings(ctx, now.Add(-cfg.MeetingLinkIdleExpiry))
	if err != nil {
		return err
	}
	logger.Info("idle_expiry_completed",
		"deleted_items", deleted,
		"pruned_forecast_runs", pruned.ForecastRunsDeleted,
		"pruned_plan_forecast_runs", pruned.PlanForecastRunsDeleted,
		"pruned_model_runs", pruned.ModelRunsDeleted,
		"deleted_anonymous_meeting_types", expiredMeetings.DeletedTypes,
		"deleted_anonymous_meeting_runs", expiredMeetings.DeletedRuns,
		"deleted_anonymous_meeting_sessions", expiredMeetings.DeletedSessions,
	)
	return nil
}

func runMigrate(cfg config.Config, logger *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()

	pool, err := store.OpenPool(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	applied, err := migrations.Apply(ctx, pool, time.Now().UTC())
	if err != nil {
		return err
	}
	logger.Info("migrations_applied", "count", applied)
	return nil
}

func runServe(cfg config.Config, logger *slog.Logger) error {
	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startupCtx, cancel := context.WithTimeout(rootCtx, startupTimeout)
	defer cancel()

	pool, err := store.OpenPool(startupCtx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	if cfg.RunMigrationsOnStart {
		applied, err := migrations.Apply(startupCtx, pool, time.Now().UTC())
		if err != nil {
			return err
		}
		logger.Info("migrations_applied", "count", applied)
	}

	verifier, err := buildVerifier(cfg)
	if err != nil {
		return err
	}
	publisher, closePublisher, err := buildPublisher(cfg, logger)
	if err != nil {
		return err
	}
	defer closePublisher()

	errReporter, closeErrReporter := buildErrorReporter(cfg, logger)
	defer closeErrReporter()

	alertDispatcher, closeAlertDispatcher := buildAlertDispatcher(cfg, logger)
	defer closeAlertDispatcher()

	repo := store.New(pool)
	svc := service.New(repo, nil, service.WithPublisher(publisher), service.WithLogger(logger))
	hudLogger := slog.New(suppressInnerHTTPRequestLogHandler{next: logger.Handler()})
	hudHandler := api.NewServer(svc, auth.NewMiddleware(verifier), repo, hudLogger).Handler()

	itemStore := items.NewStore(pool)
	itemSvc := items.NewService(itemStore, forecastAdapter{}, modelCalcAdapter{}, nil)
	itemSvc.SetLogger(logger)
	itemSvc.SetAlertDispatcher(alertDispatcher)
	itemSvc.SetVerifiedEmailLookup(buildVerifiedEmailLookup(cfg))
	itemMux := http.NewServeMux()
	items.NewHandler(itemSvc, items.HandlerConfig{
		VerifyAccount: buildAccountVerifier(verifier),
		Logger:        logger,
		WriteErrorHook: func(r *http.Request, err error) {
			errReporter.Report(r.Context(), err, false)
		},
	}).Register(itemMux)

	ssrHandler, err := buildSSRProxyHandler(cfg.SSRUpstreamURL, logger)
	if err != nil {
		return err
	}
	if ssrHandler != nil {
		logger.Info("ssr_upstream_enabled", "upstream", cfg.SSRUpstreamURL)
	}

	rootHandler := buildRootHandlerWithSSR(itemMux, hudHandler, ssrHandler, logger, errReporter)
	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           rootHandler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	itemSvc.StartAlertWorker(rootCtx)
	go runMaintenanceLoop(rootCtx, itemSvc, repo, cfg.MeetingLinkIdleExpiry, logger)
	return serveGracefullyWithDrain(rootCtx, httpServer, logger, func() {
		svc.WaitPendingPublishes()
		alertCtx, alertCancel := context.WithTimeout(context.Background(), publishDrainTimeout)
		defer alertCancel()
		if err := itemSvc.WaitAlertWorker(alertCtx); err != nil {
			logger.Warn("alert_worker_drain_timeout", "err", err)
		}
	}, publishDrainTimeout)
}

func runMaintenanceLoop(ctx context.Context, svc *items.Service, repo *store.Store, meetingLinkIdleTTL time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(idleExpiryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			utcNow := now.UTC()
			if deleted, err := svc.ExpireIdle(ctx, utcNow); err != nil {
				logger.Error("idle_expiry_failed", "err", err)
			} else if deleted > 0 {
				logger.Info("idle_expiry_completed", "deleted", deleted)
			}
			if expiredMeetings, err := repo.ExpireIdleAnonymousMeetings(ctx, utcNow.Add(-meetingLinkIdleTTL)); err != nil {
				logger.Error("anonymous_meeting_expiry_failed", "err", err)
			} else if expiredMeetings.DeletedTypes+expiredMeetings.DeletedRuns+expiredMeetings.DeletedSessions > 0 {
				logger.Info("anonymous_meeting_expiry_completed",
					"deleted_types", expiredMeetings.DeletedTypes,
					"deleted_runs", expiredMeetings.DeletedRuns,
					"deleted_sessions", expiredMeetings.DeletedSessions,
				)
			}
			if pruned, err := svc.PruneOldRuns(ctx, utcNow); err != nil {
				logger.Error("run_pruning_failed", "err", err)
			} else if pruned.ForecastRunsDeleted+pruned.PlanForecastRunsDeleted+pruned.ModelRunsDeleted > 0 {
				logger.Info("runs_pruned",
					"forecast_runs", pruned.ForecastRunsDeleted,
					"plan_forecast_runs", pruned.PlanForecastRunsDeleted,
					"model_runs", pruned.ModelRunsDeleted,
				)
			}
			if triggered, err := svc.EvaluateStaleEstimateAlerts(ctx, utcNow); err != nil {
				logger.Error("stale_estimate_alerts_failed", "err", err)
			} else if triggered > 0 {
				logger.Info("stale_estimate_alerts_triggered", "count", triggered)
			}
		}
	}
}

func buildPublisher(cfg config.Config, logger *slog.Logger) (realtime.Publisher, func(), error) {
	if !cfg.RealtimeEnabled() {
		if cfg.RealtimePartiallyConfigured() {
			logger.Warn("realtime_partially_configured",
				"has_api_url", cfg.RealtimeAPIURL != "",
				"has_app_slug", cfg.RealtimeAppSlug != "",
				"has_token", cfg.RealtimeToken != "",
				"has_client_id", cfg.RealtimeClientID != "",
				"has_client_secret", cfg.RealtimeClientSecret != "",
				"has_token_url", cfg.RealtimeTokenURL != "",
			)
		}
		return realtime.NoopPublisher{}, func() {}, nil
	}
	pubCfg := realtime.CustdPublisherConfig{
		BaseURL:       cfg.RealtimeAPIURL,
		EnvironmentID: cfg.RealtimeTargetID(),
		AppSlug:       cfg.RealtimeAppSlug,
	}
	authMode := "static_token"
	if cfg.RealtimeClientCredsConfigured() {
		pubCfg.TokenURL = cfg.RealtimeTokenURL
		pubCfg.Audience = cfg.RealtimeAPIAudience
		pubCfg.ClientID = cfg.RealtimeClientID
		pubCfg.ClientSecret = cfg.RealtimeClientSecret
		authMode = "client_credentials"
	} else {
		pubCfg.Token = cfg.RealtimeToken
	}
	pub, err := realtime.NewCustdPublisherFromConfig(pubCfg)
	if err != nil {
		return nil, nil, err
	}
	logger.Info("realtime_enabled", "app_slug", cfg.RealtimeAppSlug, "auth_mode", authMode)
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := pub.Close(ctx); err != nil {
			logger.Warn("realtime_close_failed", "err", err)
		}
	}
	return pub, cleanup, nil
}

func buildVerifier(cfg config.Config) (*auth.MultiAudienceVerifier, error) {
	if cfg.AuthIssuer == "" {
		return nil, nil
	}
	return auth.NewMultiAudienceVerifier(auth.VerifierConfig{
		Issuer:        cfg.AuthIssuer,
		EnvironmentID: cfg.AuthEnvironmentID,
		Audiences:     cfg.AuthAudiences,
		JWKSURL:       cfg.AuthJWKSURL,
	})
}

func serveGracefully(ctx context.Context, srv *http.Server, logger *slog.Logger) error {
	return serveGracefullyWithDrain(ctx, srv, logger, nil, 0)
}

func serveGracefullyWithDrain(
	ctx context.Context,
	srv *http.Server,
	logger *slog.Logger,
	waitPendingPublishes func(),
	drainTimeout time.Duration,
) error {
	errCh := make(chan error, 1)
	go func() {
		logger.Info("server_listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("server_shutting_down")
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		shutErr := srv.Shutdown(shutCtx)
		if waitPendingPublishes != nil {
			if drainTimeout <= 0 {
				drainTimeout = publishDrainTimeout
			}
			drainCtx, drainCancel := context.WithTimeout(context.Background(), drainTimeout)
			defer drainCancel()
			_ = waitPendingPublishesWithTimeout(drainCtx, waitPendingPublishes, logger)
		}
		return shutErr
	}
}

func waitPendingPublishesWithTimeout(ctx context.Context, waitFn func(), logger *slog.Logger) error {
	if waitFn == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitFn()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		if logger != nil {
			logger.Warn("realtime_publish_drain_timeout", "err", ctx.Err())
		}
		return ctx.Err()
	}
}
