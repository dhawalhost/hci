package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/uow"
)

const requestCols = `id, workspace_id, asset_id, revision_id, destination_id, note, requested_by_type, requested_by_id,
	status, decided_by_type, decided_by_id, decided_at, created_at`

func scanRequest(r rowScanner) (publishing.Request, error) {
	var (
		v                          publishing.Request
		id, ws, asset, rev, dest   string
		status                     string
		decidedType, decidedByName *string
		decided                    *time.Time
	)
	if err := r.Scan(&id, &ws, &asset, &rev, &dest, &v.Note, &v.RequestedBy.Type, &v.RequestedBy.ID,
		&status, &decidedType, &decidedByName, &decided, &v.CreatedAt); err != nil {
		return v, err
	}
	for _, f := range []struct {
		dst *identity.ID
		s   string
	}{{&v.ID, id}, {&v.WorkspaceID, ws}, {&v.AssetID, asset}, {&v.RevisionID, rev}, {&v.DestinationID, dest}} {
		parsed, err := identity.Parse(f.s)
		if err != nil {
			return v, err
		}
		*f.dst = parsed
	}
	v.Status, v.CreatedAt = publishing.RequestStatus(status), v.CreatedAt.UTC()
	if decidedType != nil && decidedByName != nil {
		v.DecidedBy = &publishing.Actor{Type: *decidedType, ID: *decidedByName}
	}
	if decided != nil {
		t := decided.UTC()
		v.DecidedAt = &t
	}
	return v, nil
}

func (s PublishingStore) CreateRequest(ctx context.Context, tx uow.Tx, v publishing.Request) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `INSERT INTO publication_requests (id, workspace_id, asset_id, revision_id, destination_id, note,
		requested_by_type, requested_by_id, status, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		v.ID.String(), v.WorkspaceID.String(), v.AssetID.String(), v.RevisionID.String(), v.DestinationID.String(), v.Note,
		v.RequestedBy.Type, v.RequestedBy.ID, string(v.Status), v.CreatedAt)
	return err
}

func (s PublishingStore) GetRequest(ctx context.Context, tx uow.Tx, ws, id identity.ID) (publishing.Request, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return publishing.Request{}, err
	}
	sql := `SELECT ` + requestCols + ` FROM publication_requests WHERE workspace_id=$1 AND id=$2`
	if tx != nil {
		sql += ` FOR UPDATE`
	}
	v, err := scanRequest(q.QueryRow(ctx, sql, ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, publishing.ErrRequestNotFound
	}
	return v, err
}

func (s PublishingStore) PendingRequest(ctx context.Context, tx uow.Tx, ws, asset, dest identity.ID) (publishing.Request, bool, error) {
	t, err := unwrap(tx)
	if err != nil {
		return publishing.Request{}, false, err
	}
	v, err := scanRequest(t.QueryRow(ctx, `SELECT `+requestCols+` FROM publication_requests
		WHERE workspace_id=$1 AND asset_id=$2 AND destination_id=$3 AND status='pending' FOR UPDATE`,
		ws.String(), asset.String(), dest.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}

func (s PublishingStore) ListRequests(ctx context.Context, ws, asset identity.ID) ([]publishing.Request, error) {
	only := ""
	if !asset.IsZero() {
		only = asset.String()
	}
	rows, err := s.DB.read(ctx).Query(ctx, `SELECT `+requestCols+` FROM publication_requests
		WHERE workspace_id=$1 AND ($2='' OR asset_id=$2)
		ORDER BY (status='pending') DESC, created_at DESC, id DESC LIMIT 100`, ws.String(), only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []publishing.Request
	for rows.Next() {
		v, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s PublishingStore) UpdateRequest(ctx context.Context, tx uow.Tx, v publishing.Request) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	var byType, byID *string
	if v.DecidedBy != nil {
		byType, byID = &v.DecidedBy.Type, &v.DecidedBy.ID
	}
	_, err = t.Exec(ctx, `UPDATE publication_requests SET status=$3, decided_by_type=$4, decided_by_id=$5, decided_at=$6
		WHERE workspace_id=$1 AND id=$2`, v.WorkspaceID.String(), v.ID.String(), string(v.Status), byType, byID, v.DecidedAt)
	return err
}
