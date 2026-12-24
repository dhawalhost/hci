// Command blog serves the public, read-only pages of the owned blog.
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

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/config"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/logging"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadBlog(os.Getenv)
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

	store := blog.PostgresStore{Pool: db.Pool, WorkspaceID: cfg.WorkspaceID, DestinationID: cfg.DestinationID}
	var subscriptions blog.Subscriptions
	if cfg.Newsletter {
		subscriptions = store
	}
	ping := db.Ping
	if !config.ReadyChecksDB(os.Getenv) {
		ping = nil
	}
	bucket, err := files.BucketFrom(os.Getenv)
	if err != nil {
		return err
	}
	handler, err := blog.NewHandler(
		blog.Site{Subscriptions: subscriptions, OnSubscribe: wake.Notify(os.Getenv("HCI_WORKER_WAKE_URL")), Media: media.Store{Pool: db.Pool, WorkspaceID: cfg.WorkspaceID},
			Files:   files.Store{Pool: db.Pool, WorkspaceID: cfg.WorkspaceID, Bucket: bucket},
			BaseURL: cfg.BaseURL, Title: cfg.Title, Tagline: cfg.Tagline, Author: cfg.Author, About: cfg.About},
		store, log, ping)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr: cfg.HTTPAddr, Handler: handler, MaxHeaderBytes: 16 << 10,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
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
	sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer scancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
