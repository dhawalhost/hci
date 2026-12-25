// Command api serves the REST API.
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

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/config"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/logging"
	httptransport "github.com/dhawalhost/hci/internal/transport/http"
	"github.com/dhawalhost/hci/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	log, err := logging.New(os.Stderr, cfg.LogLevel, cfg.LogFormat)
	if err != nil {
		return err
	}
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	db, err := postgres.Connect(connectCtx, cfg.DatabaseURL, nil)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()

	authn, err := auth.ParseStaticTokens(cfg.StaticTokens)
	if err != nil {
		return fmt.Errorf("HCI_STATIC_TOKENS: %w", err)
	}
	if authn.Len() == 0 {
		log.Info("no HCI_STATIC_TOKENS configured: only keys made in the editor work")
	} else {
		log.Warn("using static-token authentication: development/PoC only")
	}

	sec, err := app.Secrets(db, os.Getenv)
	if err != nil {
		return err
	}
	ids := identity.NewSystemGenerator()
	svc := app.NewContentService(db, ids, time.Now)
	pubSvc := app.WithPlugins(app.NewPublishingService(db, ids, time.Now, app.WithSites(app.WithDevTo(app.NewAdapters(db, ids, time.Now, cfg.BlogBaseURL), cfg.DevToBaseURL, sec), sec)),
		app.NewPluginDirectory(db, sec, time.Now))
	var ready httptransport.Pinger = db
	if !config.ReadyChecksDB(os.Getenv) {
		ready = noPing{}
	}
	handler := httptransport.NewHandler(httptransport.Deps{
		Log: log, Content: svc, Publishing: pubSvc, Auth: auth.Either{authn, auth.Keys{Pool: db.Pool, IDs: ids}}, DB: ready, IDs: ids, MaxBodyBytes: cfg.MaxBodyBytes,
	})
	srv := &http.Server{
		Addr: cfg.HTTPAddr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr, "version", version.String())
		errCh <- srv.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, scancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer scancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// noPing makes /readyz skip the database (see config.ReadyChecksDB).
type noPing struct{}

func (noPing) Ping(context.Context) error { return nil }
