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

	"hci/internal/app"
	"hci/internal/auth"
	"hci/internal/config"
	"hci/internal/identity"
	"hci/internal/persistence/postgres"
	"hci/internal/platform/logging"
	httptransport "hci/internal/transport/http"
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
		log.Warn("no HCI_STATIC_TOKENS configured: every /v1 request will be rejected")
	} else {
		log.Warn("using static-token authentication: development/PoC only")
	}

	ids := identity.NewSystemGenerator()
	svc := app.NewContentService(db, ids, time.Now)
	pubSvc := app.NewPublishingService(db, ids, time.Now, app.WithDevTo(app.NewAdapters(db, ids, time.Now, cfg.BlogBaseURL), cfg.DevToBaseURL, os.Getenv))
	handler := httptransport.NewHandler(httptransport.Deps{
		Log: log, Content: svc, Publishing: pubSvc, Auth: authn, DB: db, IDs: ids, MaxBodyBytes: cfg.MaxBodyBytes,
	})
	srv := &http.Server{
		Addr: cfg.HTTPAddr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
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
