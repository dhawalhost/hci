package app

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/devto"
	"github.com/dhawalhost/hci/internal/adapters/ghost"
	"github.com/dhawalhost/hci/internal/adapters/hashnode"
	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/adapters/wordpress"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/secrets"
)

// Secrets reads keys from the environment (env:NAME) and, when
// HCI_SECRETS_KEY is set, from the encrypted store (db:NAME).
func Secrets(db *postgres.DB, getenv func(string) string) (secrets.Combined, error) {
	store, err := secrets.NewStore(db.Pool, getenv("HCI_SECRETS_KEY"))
	return secrets.Combined{Env: secrets.Env{Getenv: getenv}, Stored: store}, err
}

// WithDevTo adds the DEV.to adapter. Secrets are read per call.
func WithDevTo(r publishing.Registry, baseURL string, sec secrets.Resolver) publishing.Registry {
	d := devto.New(baseURL, sec)
	if own, ok := r[ownedblog.Kind].(*ownedblog.Adapter); ok {
		d.MediaBase = strings.TrimRight(own.BaseURL, "/")
	}
	r[devto.Kind] = d
	return r
}

// WithSites adds the destinations for WordPress, Ghost and Hashnode. They are
// reached over public HTTPS only, and never at a private address.
func WithSites(r publishing.Registry, sec secrets.Resolver) publishing.Registry {
	h := plugins.NewClient(plugins.WithTimeout(30 * time.Second))
	wp, gh, hn := wordpress.New(h, sec), ghost.New(h, sec), hashnode.New(h, sec)
	if own, ok := r[ownedblog.Kind].(*ownedblog.Adapter); ok {
		base := strings.TrimRight(own.BaseURL, "/")
		wp.MediaBase, gh.MediaBase, hn.MediaBase = base, base, base
	}
	r[wordpress.Kind], r[ghost.Kind], r[hashnode.Kind] = wp, gh, hn
	return r
}

// NewAdapters builds the base destination registry (owned blog).
func NewAdapters(db *postgres.DB, ids *identity.Generator, clock func() time.Time, blogBaseURL string) publishing.Registry {
	return publishing.Registry{ownedblog.Kind: &ownedblog.Adapter{DB: db, IDs: ids, Clock: clock, BaseURL: blogBaseURL}}
}

// NewPublishingService assembles the publication service over PostgreSQL.
func NewPublishingService(db *postgres.DB, ids *identity.Generator, clock func() time.Time, adapters publishing.Registry) *publishing.Service {
	return &publishing.Service{
		UoW: db, Store: postgres.PublishingStore{DB: db}, Assets: postgres.AssetRepo{DB: db}, Revisions: postgres.RevisionRepo{DB: db},
		Audit: postgres.AuditRepo{}, Adapters: adapters, IDs: ids, Clock: clock,
		// A slow-polling worker is told about new work at HCI_WORKER_WAKE_URL.
		OnEnqueue: wake.Notify(os.Getenv("HCI_WORKER_WAKE_URL")),
	}
}

// NewPublishingWorker assembles the operation worker. Zero tunables use defaults.
func NewPublishingWorker(db *postgres.DB, ids *identity.Generator, clock func() time.Time, adapters publishing.Registry, owner string) *publishing.Worker {
	return &publishing.Worker{
		UoW: db, Store: postgres.PublishingStore{DB: db}, Assets: postgres.AssetRepo{DB: db}, Revisions: postgres.RevisionRepo{DB: db},
		Audit: postgres.AuditRepo{}, Adapters: adapters, IDs: ids, Clock: clock, Owner: owner,
	}
}

// NewPluginDirectory finds the destinations that plugins provide. Plugins are
// called over HTTPS only, and never at a private address, within thirty seconds.
func NewPluginDirectory(db *postgres.DB, sec secrets.Resolver, clock func() time.Time) *plugins.Directory {
	return &plugins.Directory{Store: postgres.PluginStore{DB: db}, Secrets: sec, Clock: clock,
		HTTP: plugins.NewClient(plugins.WithTimeout(30 * time.Second))}
}

// WithPlugins lets a publishing service register and use plugin destinations.
func WithPlugins(s *publishing.Service, d publishing.Dynamic) *publishing.Service {
	s.Dynamic = d
	return s
}

// NewPluginService manages installed plugins. It reaches plugins over public
// HTTPS only. Without a secrets store, plugins cannot be installed.
func NewPluginService(db *postgres.DB, ids *identity.Generator, store *secrets.Store, clock func() time.Time) *plugins.Service {
	svc := &plugins.Service{UoW: db, Store: postgres.PluginStore{DB: db}, Audit: postgres.AuditRepo{}, IDs: ids, Clock: clock,
		HTTP: plugins.NewClient(plugins.WithTimeout(10 * time.Second))}
	if store != nil {
		svc.Secrets = store
	}
	svc.Keys = postgres.SiteKeys{Pool: db.Pool}
	svc.BlogURL = os.Getenv("HCI_BLOG_BASE_URL")
	return svc
}

// PluginMailer lets the bundled "Email me" plugin send through the newsletter's
// mail account.
type PluginMailer struct{ Mail newsletter.Mailer }

// Send implements plugins.Mailer.
func (m PluginMailer) Send(ctx context.Context, to, subject, text string) error {
	return m.Mail.Send(ctx, newsletter.Message{To: to, Subject: subject, Text: text})
}
