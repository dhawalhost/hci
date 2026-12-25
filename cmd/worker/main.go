// Command worker executes publication operations and drains the outbox.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/config"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/logging"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/schedule"
	"github.com/dhawalhost/hci/internal/social"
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
	w := app.NewPublishingWorker(db, ids, time.Now, app.WithSites(app.WithDevTo(app.NewAdapters(db, ids, time.Now, cfg.BlogBaseURL), cfg.DevToBaseURL, sec), sec),
		fmt.Sprintf("%s-%d", host, os.Getpid()))
	w.Log = log
	w.Dynamic = app.NewPluginDirectory(db, sec, time.Now)
	// A request can end the sleep early, so the worker may poll rarely and a
	// serverless database can suspend between polls.
	workWake, mailWake, hookWake, timeWake, socialWake := wake.New(), wake.New(), wake.New(), wake.New(), wake.New()
	w.Wake = workWake.C()
	w.After = func() { // a finished publication may owe subscribers and followers a post
		mailWake.Kick()
		socialWake.Kick()
	}
	if addr := os.Getenv("HCI_WORKER_WAKE_ADDR"); addr != "" {
		wakeSrv := &http.Server{Addr: addr, Handler: wake.Handler(workWake, mailWake, hookWake, timeWake, socialWake), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := wakeSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Error("wake listener", "err", err.Error())
			}
		}()
		defer func() { _ = wakeSrv.Close() }()
	}
	smtp, mailOn, err := newsletter.SMTPFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	watched := newsletter.Watched{Mailer: smtp, Pool: db.Pool, Log: log}
	if mailOn {
		title := os.Getenv("HCI_BLOG_TITLE")
		if title == "" {
			title = "Blog"
		}
		sender := &newsletter.Sender{Pool: db.Pool, Mail: watched, BlogBaseURL: cfg.BlogBaseURL, Title: title, Log: log, Wake: mailWake.C()}
		every := max(cfg.WorkerPoll, 5*time.Second)
		done := make(chan struct{})
		go func() { defer close(done); sender.Run(ctx, every) }()
		defer func() { <-done }()
	}
	// Plugins hear about events through signed webhooks. The outbox sink queues
	// them; the dispatcher sends them, retrying with backoff.
	deliveries := postgres.DeliveryStore{DB: db}
	w.Drained = hookWake.Kick
	fan := &plugins.Fanout{Store: deliveries, IDs: ids, Clock: time.Now}
	disp := &plugins.Dispatcher{Deliveries: deliveries, Plugins: postgres.PluginStore{DB: db}, Secrets: sec,
		HTTP: plugins.NewClient(), Clock: time.Now, Log: log, Wake: hookWake.C(), Posts: postgres.Posts{Pool: db.Pool}}
	if mailOn {
		disp.Mail = app.PluginMailer{Mail: watched}
	}
	hooksDone := make(chan struct{})
	go func() { defer close(hooksDone); disp.Run(ctx, max(cfg.WorkerPoll, 5*time.Second)) }()
	defer func() { <-hooksDone }()

	// Posts the owner set to go out later.
	pubs := app.WithPlugins(app.NewPublishingService(db, ids, time.Now, w.Adapters), app.NewPluginDirectory(db, sec, time.Now))
	pubs.OnEnqueue = workWake.Kick
	runner := &schedule.Runner{Book: schedule.Book{Pool: db.Pool}, Publishing: pubs, Clock: time.Now, Log: log, Wake: timeWake.C(), After: mailWake.Kick}
	if mailOn {
		runner.Newsletter = &newsletter.List{Pool: db.Pool}
	}
	timeDone := make(chan struct{})
	go func() { defer close(timeDone); runner.Run(ctx, max(cfg.WorkerPoll, 5*time.Second)) }()
	defer func() { <-timeDone }()

	// Followers on the social web. It needs the blog's public address and somewhere to keep a key.
	if base := strings.TrimRight(cfg.BlogBaseURL, "/"); base != "" && sec.Stored != nil {
		people := &social.Runner{Pool: db.Pool, Service: app.NewSocial(db, sec, base, log), Wake: socialWake.C()}
		socialDone := make(chan struct{})
		go func() { defer close(socialDone); people.Run(ctx, max(cfg.WorkerPoll, 5*time.Second)) }()
		defer func() { <-socialDone }()
	}

	log.Info("worker started", "version", version.String(), "owner", w.Owner, "poll", cfg.WorkerPoll.String())
	// The sink logs identifiers only: events never carry article bodies.
	w.Run(ctx, cfg.WorkerPoll, func(ctx context.Context, e publishing.OutboxEvent) error {
		log.Info("outbox event", "event_id", e.ID.String(), "type", e.EventType, "aggregate", e.AggregateID.String())
		return fan.Handle(ctx, plugins.Event{ID: e.ID, WorkspaceID: e.WorkspaceID, Type: e.EventType, AggregateID: e.AggregateID,
			Payload: e.Payload, At: e.CreatedAt})
	})
	log.Info("worker stopped")
	return nil
}
