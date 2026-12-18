// Package app is the composition root shared by binaries and tests.
package app

import (
	"context"
	"os"
	"time"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/persistence/postgres"
	"github.com/dhawalhost/hci/internal/platform/wake"
	"github.com/dhawalhost/hci/internal/uow"
)

// wakingUoW tells a sleeping worker, after each committed change, to look at the
// outbox. A new revision is announced there for plugins to hear about.
type wakingUoW struct {
	uow.UnitOfWork
	notify func()
}

func (w wakingUoW) WithinTransaction(ctx context.Context, fn func(context.Context, uow.Tx) error) error {
	if err := w.UnitOfWork.WithinTransaction(ctx, fn); err != nil {
		return err
	}
	w.notify()
	return nil
}

// NewContentService assembles the content service over PostgreSQL.
func NewContentService(db *postgres.DB, ids *identity.Generator, clock func() time.Time) *content.Service {
	return &content.Service{
		UoW:          wakingUoW{UnitOfWork: db, notify: wake.Notify(os.Getenv("HCI_WORKER_WAKE_URL"))},
		Assets:       postgres.AssetRepo{DB: db},
		Revisions:    postgres.RevisionRepo{DB: db},
		Sources:      postgres.SourceRepo{DB: db},
		Conflicts:    postgres.ConflictRepo{DB: db},
		Observations: postgres.ObservationRepo{DB: db},
		Audit:        postgres.AuditRepo{},
		Idem:         postgres.IdempotencyRepo{},
		IDs:          ids,
		Clock:        clock,
		Limits:       content.DefaultLimits(),
	}
}
