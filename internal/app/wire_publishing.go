package app

import (
	"time"

	"hci/internal/adapters/devto"
	"hci/internal/adapters/ownedblog"
	"hci/internal/identity"
	"hci/internal/persistence/postgres"
	"hci/internal/publishing"
	"hci/internal/secrets"
)

// WithDevTo adds the DEV.to adapter. Secrets are read from the environment per call.
func WithDevTo(r publishing.Registry, baseURL string, getenv func(string) string) publishing.Registry {
	r[devto.Kind] = devto.New(baseURL, secrets.Env{Getenv: getenv})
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
	}
}

// NewPublishingWorker assembles the operation worker. Zero tunables use defaults.
func NewPublishingWorker(db *postgres.DB, ids *identity.Generator, clock func() time.Time, adapters publishing.Registry, owner string) *publishing.Worker {
	return &publishing.Worker{
		UoW: db, Store: postgres.PublishingStore{DB: db}, Assets: postgres.AssetRepo{DB: db}, Revisions: postgres.RevisionRepo{DB: db},
		Audit: postgres.AuditRepo{}, Adapters: adapters, IDs: ids, Clock: clock, Owner: owner,
	}
}
