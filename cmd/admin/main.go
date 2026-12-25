// Command admin serves the owner's web editor.
package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/admin"
	"github.com/dhawalhost/hci/internal/app"
	"github.com/dhawalhost/hci/internal/config"
	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/logging"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/plugins"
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
	cfg, err := config.LoadAdmin(os.Getenv)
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

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := postgres.Connect(cctx, cfg.DatabaseURL, nil)
	if err != nil {
		return err
	}
	defer db.Close()

	sec, err := app.Secrets(db, os.Getenv)
	if err != nil {
		return err
	}
	bucket, err := files.BucketFrom(os.Getenv)
	if err != nil {
		return err
	}
	ids := identity.NewSystemGenerator()
	ping := db.Pool.Ping
	if !config.ReadyChecksDB(os.Getenv) {
		ping = nil
	}
	devtoAPI := devto.New("https://dev.to", sec)
	var people *social.Service
	if base := strings.TrimRight(os.Getenv("HCI_BLOG_BASE_URL"), "/"); base != "" && sec.Stored != nil {
		people = app.NewSocial(db, sec, base, log)(cfg.WorkspaceID)
	}
	handler, err := admin.NewHandler(cctx, admin.Config{BaseURL: cfg.BaseURL, Issuer: cfg.Issuer, ClientID: cfg.ClientID,
		ClientSecret: cfg.ClientSecret, AllowedEmails: cfg.AllowedEmails, SessionKey: cfg.SessionKey, WorkspaceID: cfg.WorkspaceID},
		admin.Services{Content: app.NewContentService(db, ids, time.Now),
			Publishing: app.WithPlugins(app.NewPublishingService(db, ids, time.Now, app.WithSites(app.WithDevTo(app.NewAdapters(db, ids, time.Now, ""), "https://dev.to", sec), sec)),
				app.NewPluginDirectory(db, sec, time.Now)),
			Social: people, Keys: sec.Stored, Plugins: app.NewPluginService(db, ids, sec.Stored, time.Now), DevTo: devtoAPI, Sites: admin.DefaultSites(plugins.NewClient(plugins.WithTimeout(30*time.Second)), plugins.NewClient().CheckURL), Data: admin.Queries{Pool: db.Pool}, BlogURL: os.Getenv("HCI_BLOG_BASE_URL"), BlogTitle: os.Getenv("HCI_BLOG_TITLE"), Newsletter: subscriberList(db.Pool),
			Fetch: plugins.NewClient(plugins.WithTimeout(8 * time.Second)), Wake: wake.Notify(os.Getenv("HCI_WORKER_WAKE_URL")),
			Posts: admin.PostList{Pool: db.Pool}, Media: &media.Store{Pool: db.Pool, WorkspaceID: cfg.WorkspaceID.String()}, Files: &files.Store{Pool: db.Pool, WorkspaceID: cfg.WorkspaceID.String(), Bucket: bucket}, Ping: ping}, log, time.Now)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("editor listening", "addr", cfg.HTTPAddr, "version", version.String())
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// subscriberList is nil unless email sign-up is on, so the editor offers no
// button that nothing would act on.
func subscriberList(pool *pgxpool.Pool) *newsletter.List {
	if os.Getenv("HCI_BLOG_NEWSLETTER") != "1" {
		return nil
	}
	return &newsletter.List{Pool: pool}
}
