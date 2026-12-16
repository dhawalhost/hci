// Package app is the composition root shared by binaries and tests.
package app

import (
	"time"

	"hci/internal/content"
	"hci/internal/identity"
	"hci/internal/persistence/postgres"
)

// NewContentService assembles the content service over PostgreSQL.
func NewContentService(db *postgres.DB, ids *identity.Generator, clock func() time.Time) *content.Service {
	return &content.Service{
		UoW:          db,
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
