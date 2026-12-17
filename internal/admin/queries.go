package admin

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// Queries reads the workspace-wide lists the management pages show. Every query
// is limited to one workspace; changes go through the services.
type Queries struct{ Pool *pgxpool.Pool }

// ActivityRow is one publishing operation.
type ActivityRow struct {
	Operation, Publication, Asset, Title, Kind, Place string
	Type                                              publishing.OperationType
	Status                                            publishing.OperationStatus
	State                                             publishing.PublicationStatus
	Error, URL, Desired                               string
	Remote                                            bool
	Draft, HeldAsDraft                                bool // of the operation; of the publication
	Updated                                           time.Time

	// What the owner can do now; set on a post's latest operation only.
	Retry, Check, Overwrite bool
}

// ConflictRow is one conflict in the list.
type ConflictRow struct {
	ID, Asset, Title, Status string
	Detected                 time.Time
}

// SourceRow is one source in the list.
type SourceRow struct {
	ID, Asset, Title, Kind, Provider, Location, Authority string
	Write                                                 bool
	Observed                                              *time.Time
}

const titleOf = `COALESCE(NULLIF((SELECT r.document->'metadata'->>'title' FROM content_revisions r
	WHERE r.workspace_id=a.workspace_id AND r.id=a.head_revision_id),''), a.title)`

func collect[T any](rows pgx.Rows, err error, scan func(pgx.Rows, *T) error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Activity returns the newest 100 operations.
func (q Queries) Activity(ctx context.Context, ws identity.ID) ([]ActivityRow, error) {
	rows, err := q.Pool.Query(ctx, `
		SELECT o.id, p.id, a.id, `+titleOf+`, d.kind, d.account_id, o.operation_type, o.status, p.status,
		       COALESCE(o.last_error_message,''), COALESCE(p.remote_url,''), o.desired_revision_id,
		       p.remote_content_id IS NOT NULL, o.draft, p.draft, o.updated_at
		FROM publication_operations o
		JOIN publications p ON p.workspace_id=o.workspace_id AND p.id=o.publication_id
		JOIN destinations d ON d.workspace_id=p.workspace_id AND d.id=p.destination_id
		JOIN content_assets a ON a.workspace_id=p.workspace_id AND a.id=p.asset_id
		WHERE o.workspace_id=$1 ORDER BY o.created_at DESC, o.id DESC LIMIT 100`, ws.String())
	return collect(rows, err, func(r pgx.Rows, v *ActivityRow) error {
		return r.Scan(&v.Operation, &v.Publication, &v.Asset, &v.Title, &v.Kind, &v.Place, &v.Type, &v.Status, &v.State,
			&v.Error, &v.URL, &v.Desired, &v.Remote, &v.Draft, &v.HeldAsDraft, &v.Updated)
	})
}

// Conflicts returns open conflicts first, then the newest closed ones.
func (q Queries) Conflicts(ctx context.Context, ws identity.ID) ([]ConflictRow, error) {
	rows, err := q.Pool.Query(ctx, `
		SELECT c.id, a.id, `+titleOf+`, c.status, c.detected_at FROM content_conflicts c
		JOIN content_assets a ON a.workspace_id=c.workspace_id AND a.id=c.asset_id
		WHERE c.workspace_id=$1 ORDER BY (c.status='open') DESC, c.detected_at DESC LIMIT 100`, ws.String())
	return collect(rows, err, func(r pgx.Rows, v *ConflictRow) error {
		return r.Scan(&v.ID, &v.Asset, &v.Title, &v.Status, &v.Detected)
	})
}

// Sources returns sources, of one post if asset is given.
func (q Queries) Sources(ctx context.Context, ws identity.ID, asset string) ([]SourceRow, error) {
	rows, err := q.Pool.Query(ctx, `
		SELECT s.id, a.id, `+titleOf+`, s.kind, s.provider, COALESCE(s.location,''), s.authority_mode, s.write_enabled, s.last_observed_at
		FROM content_sources s JOIN content_assets a ON a.workspace_id=s.workspace_id AND a.id=s.asset_id
		WHERE s.workspace_id=$1 AND ($2='' OR s.asset_id=$2) ORDER BY s.updated_at DESC, s.id DESC LIMIT 200`, ws.String(), asset)
	return collect(rows, err, func(r pgx.Rows, v *SourceRow) error {
		return r.Scan(&v.ID, &v.Asset, &v.Title, &v.Kind, &v.Provider, &v.Location, &v.Authority, &v.Write, &v.Observed)
	})
}
