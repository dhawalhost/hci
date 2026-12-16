// Command worker executes publication operations and drains the outbox.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"hci/internal/app"
	"hci/internal/config"
	"hci/internal/identity"
	"hci/internal/persistence/postgres"
	"hci/internal/platform/logging"
	"hci/internal/publishing"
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

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	db, err := postgres.Connect(cctx, cfg.DatabaseURL, nil)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()

	ids := identity.NewSystemGenerator()
	host, _ := os.Hostname()
	w := app.NewPublishingWorker(db, ids, time.Now, app.WithDevTo(app.NewAdapters(db, ids, time.Now, cfg.BlogBaseURL), cfg.DevToBaseURL, os.Getenv),
		fmt.Sprintf("%s-%d", host, os.Getpid()))
	w.Log = log
	log.Info("worker started", "owner", w.Owner, "poll", cfg.WorkerPoll.String())
	// The default sink only logs identifiers: events never carry article bodies.
	w.Run(ctx, cfg.WorkerPoll, func(_ context.Context, e publishing.OutboxEvent) error {
		log.Info("outbox event", "event_id", e.ID.String(), "type", e.EventType, "aggregate", e.AggregateID.String())
		return nil
	})
	log.Info("worker stopped")
	return nil
}
