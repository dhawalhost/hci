package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type AuditRepo struct{}

func (AuditRepo) Record(ctx context.Context, tx uow.Tx, e audit.Event) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	md := e.Metadata
	if len(md) == 0 {
		md = []byte(`{}`)
	}
	_, err = t.Exec(ctx, `INSERT INTO audit_events
		(id, workspace_id, actor_type, actor_id, action, resource_type, resource_id, request_id, metadata, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		e.ID.String(), e.WorkspaceID.String(), e.ActorType, e.ActorID, e.Action, e.ResourceType,
		e.ResourceID.String(), e.RequestID, []byte(md), e.CreatedAt)
	return err
}

type IdempotencyRepo struct{}

func (IdempotencyRepo) Begin(ctx context.Context, tx uow.Tx, rec idempotency.Record, now time.Time) (idempotency.Record, bool, error) {
	t, err := unwrap(tx)
	if err != nil {
		return rec, false, err
	}
	// Drop an expired record for this key so it can be reused.
	if _, err := t.Exec(ctx, `DELETE FROM idempotency_records
		WHERE workspace_id=$1 AND actor_id=$2 AND idempotency_key=$3 AND expires_at < $4`,
		rec.WorkspaceID.String(), rec.ActorID, rec.Key, now); err != nil {
		return rec, false, err
	}
	// A concurrent claimant blocks on the unique index until its transaction
	// ends; afterwards DO NOTHING yields no row and we read the winner's record.
	tag, err := t.Exec(ctx, `INSERT INTO idempotency_records
		(id, workspace_id, actor_id, idempotency_key, request_hash, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (workspace_id, actor_id, idempotency_key) DO NOTHING`,
		rec.ID.String(), rec.WorkspaceID.String(), rec.ActorID, rec.Key, rec.RequestHash, now, rec.ExpiresAt)
	if err != nil {
		return rec, false, err
	}
	if tag.RowsAffected() == 1 {
		return rec, true, nil
	}
	var ex idempotency.Record
	var id, ws string
	var status *int
	var body []byte
	err = t.QueryRow(ctx, `SELECT id, workspace_id, actor_id, idempotency_key, request_hash,
		response_status, response_body, expires_at FROM idempotency_records
		WHERE workspace_id=$1 AND actor_id=$2 AND idempotency_key=$3`,
		rec.WorkspaceID.String(), rec.ActorID, rec.Key).
		Scan(&id, &ws, &ex.ActorID, &ex.Key, &ex.RequestHash, &status, &body, &ex.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return rec, false, errors.New("idempotency: record vanished after conflict")
	}
	if err != nil {
		return rec, false, err
	}
	ex.ID, ex.WorkspaceID = identity.MustParse(id), identity.MustParse(ws)
	if status != nil {
		ex.ResponseStatus = *status
	}
	ex.ResponseBody = body
	return ex, false, nil
}

func (IdempotencyRepo) Complete(ctx context.Context, tx uow.Tx, ws, id identity.ID, status int, body []byte, resource identity.ID) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	tag, err := t.Exec(ctx, `UPDATE idempotency_records
		SET response_status=$3, response_body=$4, resource_id=$5
		WHERE workspace_id=$1 AND id=$2`, ws.String(), id.String(), status, body, resource.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("idempotency: record not found to complete")
	}
	return nil
}

// WorkspaceRepo provisions tenants. It requires the owner role, not hci_runtime.
type WorkspaceRepo struct{ DB *DB }

func (r WorkspaceRepo) Create(ctx context.Context, id identity.ID, name string, now time.Time) error {
	_, err := r.DB.Pool.Exec(ctx, `INSERT INTO workspaces (id, name, created_at) VALUES ($1,$2,$3)`,
		id.String(), name, now)
	return err
}
