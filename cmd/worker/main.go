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

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/config"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/logging"
	"github.com/dhawalhost/hci/internal/publishing"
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

	sec, err := app.Secrets(db, os.Getenv)
	if err != nil {
		return err
	}
	ids := identity.NewSystemGenerator()
	host, _ := os.Hostname()
	w := app.NewPublishingWorker(db, ids, time.Now, app.WithDevTo(app.NewAdapters(db, ids, time.Now, cfg.BlogBaseURL), cfg.DevToBaseURL, sec),
		fmt.Sprintf("%s-%d", host, os.Getpid()))
	w.Log = log
	smtp, mailOn, err := newsletter.SMTPFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if mailOn {
		title := os.Getenv("HCI_BLOG_TITLE")
		if title == "" {
			title = "Blog"
		}
		sender := &newsletter.Sender{Pool: db.Pool, Mail: smtp, BlogBaseURL: cfg.BlogBaseURL, Title: title, Log: log}
		done := make(chan struct{})
		go func() { defer close(done); sender.Run(ctx, 5*time.Second) }()
		defer func() { <-done }()
	}
	log.Info("worker started", "owner", w.Owner, "poll", cfg.WorkerPoll.String())
	// The default sink only logs identifiers: events never carry article bodies.
	w.Run(ctx, cfg.WorkerPoll, func(_ context.Context, e publishing.OutboxEvent) error {
		log.Info("outbox event", "event_id", e.ID.String(), "type", e.EventType, "aggregate", e.AggregateID.String())
		return nil
	})
	log.Info("worker stopped")
	return nil
}
