package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/uow"
)

// PublishingStore implements publishing.Store.
type PublishingStore struct{ DB *DB }

func nz(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---- destinations --------------------------------------------------------

const destCols = `id, workspace_id, kind, account_id, config_ref, capabilities, created_at`

func scanDest(r rowScanner) (publishing.Destination, error) {
	var d publishing.Destination
	var id, ws string
	var cfg *string
	if err := r.Scan(&id, &ws, &d.Kind, &d.AccountID, &cfg, &d.Capabilities, &d.CreatedAt); err != nil {
		return d, err
	}
	d.ID, d.WorkspaceID, d.ConfigRef, d.CreatedAt = identity.MustParse(id), identity.MustParse(ws), deref(cfg), d.CreatedAt.UTC()
	return d, nil
}

func (s PublishingStore) CreateDestination(ctx context.Context, tx uow.Tx, d publishing.Destination) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	caps := d.Capabilities
	if len(caps) == 0 {
		caps = json.RawMessage(`{}`)
	}
	_, err = t.Exec(ctx, `INSERT INTO destinations (`+destCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		d.ID.String(), d.WorkspaceID.String(), d.Kind, d.AccountID, nz(d.ConfigRef), caps, d.CreatedAt)
	if pe := pgErr(err); pe != nil && pe.Code == "23505" {
		return publishing.ErrDestinationExists
	}
	return err
}

func (s PublishingStore) GetDestination(ctx context.Context, tx uow.Tx, ws, id identity.ID) (publishing.Destination, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return publishing.Destination{}, err
	}
	d, err := scanDest(q.QueryRow(ctx, `SELECT `+destCols+` FROM destinations WHERE workspace_id=$1 AND id=$2`, ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, publishing.ErrDestinationNotFound
	}
	return d, err
}

func (s PublishingStore) ListDestinations(ctx context.Context, ws identity.ID) ([]publishing.Destination, error) {
	rows, err := s.DB.read(ctx).Query(ctx, `SELECT `+destCols+` FROM destinations WHERE workspace_id=$1 ORDER BY id`, ws.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []publishing.Destination{}
	for rows.Next() {
		d, err := scanDest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ---- publications --------------------------------------------------------

const pubCols = `id, workspace_id, asset_id, destination_id, remote_content_id, remote_url, canonical_url,
	delivered_revision_id, remote_version_token, status, last_verified_at, last_observation, created_at, updated_at,
	draft, requested_canonical_url`

func scanPub(r rowScanner) (publishing.Publication, error) {
	var p publishing.Publication
	var id, ws, aid, did, status string
	var rc, ru, cu, del, tok, want *string
	if err := r.Scan(&id, &ws, &aid, &did, &rc, &ru, &cu, &del, &tok, &status, &p.LastVerifiedAt, &p.LastObservation,
		&p.CreatedAt, &p.UpdatedAt, &p.Draft, &want); err != nil {
		return p, err
	}
	p.ID, p.WorkspaceID, p.AssetID, p.DestinationID = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(aid), identity.MustParse(did)
	p.RemoteContentID, p.RemoteURL, p.CanonicalURL, p.RemoteVersionToken = deref(rc), deref(ru), deref(cu), deref(tok)
	p.DeliveredRevisionID = optID(del)
	p.RequestedCanonical = deref(want)
	p.Status = publishing.PublicationStatus(status)
	p.CreatedAt, p.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	return p, nil
}

func (s PublishingStore) CreatePublication(ctx context.Context, tx uow.Tx, p publishing.Publication) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `INSERT INTO publications (id, workspace_id, asset_id, destination_id, status, created_at, updated_at, requested_canonical_url)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, p.ID.String(), p.WorkspaceID.String(), p.AssetID.String(), p.DestinationID.String(),
		string(p.Status), p.CreatedAt, p.UpdatedAt, nz(p.RequestedCanonical))
	if pe := pgErr(err); pe != nil {
		switch pe.Code {
		case "23505":
			return publishing.ErrPublicationExists
		case "23503":
			return publishing.ErrDestinationNotFound
		}
	}
	return err
}

func (s PublishingStore) GetPublication(ctx context.Context, tx uow.Tx, ws, id identity.ID, forUpdate bool) (publishing.Publication, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return publishing.Publication{}, err
	}
	sql := `SELECT ` + pubCols + ` FROM publications WHERE workspace_id=$1 AND id=$2`
	if forUpdate {
		sql += ` FOR UPDATE`
	}
	p, err := scanPub(q.QueryRow(ctx, sql, ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, publishing.ErrPublicationNotFound
	}
	return p, err
}

func (s PublishingStore) ListPublications(ctx context.Context, ws, assetID identity.ID) ([]publishing.Publication, error) {
	rows, err := s.DB.read(ctx).Query(ctx, `SELECT `+pubCols+` FROM publications WHERE workspace_id=$1 AND asset_id=$2 ORDER BY id`,
		ws.String(), assetID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []publishing.Publication{}
	for rows.Next() {
		p, err := scanPub(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s PublishingStore) UpdatePublication(ctx context.Context, tx uow.Tx, p publishing.Publication) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	obs := []byte(p.LastObservation)
	if len(obs) == 0 {
		obs = nil
	}
	tag, err := t.Exec(ctx, `UPDATE publications SET remote_content_id=$3, remote_url=$4, canonical_url=$5,
		delivered_revision_id=$6, remote_version_token=$7, status=$8, last_verified_at=$9, last_observation=$10, updated_at=$11, draft=$12
		WHERE workspace_id=$1 AND id=$2`, p.WorkspaceID.String(), p.ID.String(), nz(p.RemoteContentID), nz(p.RemoteURL),
		nz(p.CanonicalURL), optStr(p.DeliveredRevisionID), nz(p.RemoteVersionToken), string(p.Status), p.LastVerifiedAt, obs, p.UpdatedAt, p.Draft)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return publishing.ErrPublicationNotFound
	}
	return nil
}

// ---- operations ----------------------------------------------------------

const opCols = `id, workspace_id, publication_id, asset_id, operation_type, desired_revision_id, overwrite_remote,
	idempotency_key, request_hash, status, attempt_count, next_attempt_at, lease_owner, lease_expires_at,
	last_error_code, last_error_message, actor_type, actor_id, request_id, created_at, updated_at, draft`

func scanOp(r rowScanner) (publishing.Operation, error) {
	var o publishing.Operation
	var id, ws, pid, aid, typ, desired, status string
	var owner, code, msg *string
	if err := r.Scan(&id, &ws, &pid, &aid, &typ, &desired, &o.OverwriteRemote, &o.IdempotencyKey, &o.RequestHash, &status,
		&o.AttemptCount, &o.NextAttemptAt, &owner, &o.LeaseExpiresAt, &code, &msg, &o.Actor.Type, &o.Actor.ID, &o.RequestID,
		&o.CreatedAt, &o.UpdatedAt, &o.Draft); err != nil {
		return o, err
	}
	o.ID, o.WorkspaceID, o.PublicationID, o.AssetID = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(pid), identity.MustParse(aid)
	o.DesiredRevisionID = identity.MustParse(desired)
	o.Type, o.Status = publishing.OperationType(typ), publishing.OperationStatus(status)
	o.LeaseOwner, o.LastErrorCode, o.LastErrorMessage = deref(owner), deref(code), deref(msg)
	o.CreatedAt, o.UpdatedAt = o.CreatedAt.UTC(), o.UpdatedAt.UTC()
	return o, nil
}

func (s PublishingStore) CreateOperation(ctx context.Context, tx uow.Tx, o publishing.Operation) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `INSERT INTO publication_operations (`+opCols+`) VALUES
		($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		o.ID.String(), o.WorkspaceID.String(), o.PublicationID.String(), o.AssetID.String(), string(o.Type),
		o.DesiredRevisionID.String(), o.OverwriteRemote, o.IdempotencyKey, o.RequestHash, string(o.Status), o.AttemptCount,
		o.NextAttemptAt, nz(o.LeaseOwner), o.LeaseExpiresAt, nz(o.LastErrorCode), nz(o.LastErrorMessage), o.Actor.Type, o.Actor.ID,
		o.RequestID, o.CreatedAt, o.UpdatedAt, o.Draft)
	return err
}

func (s PublishingStore) GetOperation(ctx context.Context, tx uow.Tx, ws, id identity.ID) (publishing.Operation, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return publishing.Operation{}, err
	}
	o, err := scanOp(q.QueryRow(ctx, `SELECT `+opCols+` FROM publication_operations WHERE workspace_id=$1 AND id=$2`, ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return o, publishing.ErrOperationNotFound
	}
	return o, err
}

func (s PublishingStore) GetActiveOperation(ctx context.Context, tx uow.Tx, ws, pubID identity.ID) (publishing.Operation, bool, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return publishing.Operation{}, false, err
	}
	o, err := scanOp(q.QueryRow(ctx, `SELECT `+opCols+` FROM publication_operations
		WHERE workspace_id=$1 AND publication_id=$2 AND status IN ('queued','running','retry_wait','needs_reconciliation')`, ws.String(), pubID.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return o, false, nil
	}
	return o, err == nil, err
}

func (s PublishingStore) GetOperationByKey(ctx context.Context, tx uow.Tx, ws identity.ID, key string) (publishing.Operation, bool, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return publishing.Operation{}, false, err
	}
	o, err := scanOp(q.QueryRow(ctx, `SELECT `+opCols+` FROM publication_operations WHERE workspace_id=$1 AND idempotency_key=$2`, ws.String(), key))
	if errors.Is(err, pgx.ErrNoRows) {
		return o, false, nil
	}
	return o, err == nil, err
}

// ClaimOperation leases the next due operation. A "running" operation whose lease
// expired is claimable too, but flagged ReconcileFirst: the dead worker may have
// reached the remote.
func (s PublishingStore) ClaimOperation(ctx context.Context, tx uow.Tx, now time.Time, owner string, lease time.Duration) (publishing.Claimed, bool, error) {
	t, err := unwrap(tx)
	if err != nil {
		return publishing.Claimed{}, false, err
	}
	o, err := scanOp(t.QueryRow(ctx, `SELECT `+opCols+` FROM publication_operations
		WHERE (status IN ('queued','retry_wait','needs_reconciliation') AND (next_attempt_at IS NULL OR next_attempt_at <= $1))
		   OR (status = 'running' AND lease_expires_at < $1)
		ORDER BY COALESCE(next_attempt_at, created_at), id
		FOR UPDATE SKIP LOCKED LIMIT 1`, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return publishing.Claimed{}, false, nil
	}
	if err != nil {
		return publishing.Claimed{}, false, err
	}
	c := publishing.Claimed{Operation: o, ReconcileFirst: o.Status == publishing.OpRunning || o.Status == publishing.OpNeedsReconcile}
	exp := now.Add(lease)
	c.Status, c.LeaseOwner, c.LeaseExpiresAt, c.AttemptCount, c.UpdatedAt = publishing.OpRunning, owner, &exp, o.AttemptCount+1, now
	if _, err := t.Exec(ctx, `UPDATE publication_operations SET status='running', lease_owner=$2, lease_expires_at=$3,
		attempt_count=$4, updated_at=$5 WHERE id=$1`, o.ID.String(), owner, exp, c.AttemptCount, now); err != nil {
		return publishing.Claimed{}, false, err
	}
	return c, true, nil
}

func (s PublishingStore) UpdateOperationFenced(ctx context.Context, tx uow.Tx, o publishing.Operation) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	tag, err := t.Exec(ctx, `UPDATE publication_operations SET status=$3, next_attempt_at=$4, lease_owner=NULL, lease_expires_at=NULL,
		last_error_code=$5, last_error_message=$6, updated_at=$7
		WHERE id=$1 AND status='running' AND lease_owner=$2 AND attempt_count=$8`,
		o.ID.String(), o.LeaseOwner, string(o.Status), o.NextAttemptAt,
		nz(o.LastErrorCode), nz(o.LastErrorMessage), o.UpdatedAt, o.AttemptCount)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return publishing.ErrLeaseLost
	}
	return nil
}

// ---- outbox --------------------------------------------------------------

func (s PublishingStore) InsertOutbox(ctx context.Context, tx uow.Tx, e publishing.OutboxEvent) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `INSERT INTO outbox_events (id, workspace_id, aggregate_type, aggregate_id, event_type, payload, available_at, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, e.ID.String(), e.WorkspaceID.String(), e.AggregateType, e.AggregateID.String(),
		e.EventType, []byte(e.Payload), e.AvailableAt, e.CreatedAt)
	return err
}

func (s PublishingStore) ClaimOutbox(ctx context.Context, tx uow.Tx, now time.Time, limit int) ([]publishing.OutboxEvent, error) {
	t, err := unwrap(tx)
	if err != nil {
		return nil, err
	}
	rows, err := t.Query(ctx, `SELECT id, workspace_id, aggregate_type, aggregate_id, event_type, payload, available_at, attempts, created_at
		FROM outbox_events WHERE processed_at IS NULL AND available_at <= $1
		ORDER BY available_at, id FOR UPDATE SKIP LOCKED LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []publishing.OutboxEvent
	for rows.Next() {
		var e publishing.OutboxEvent
		var id, ws, agg string
		var payload []byte
		if err := rows.Scan(&id, &ws, &e.AggregateType, &agg, &e.EventType, &payload, &e.AvailableAt, &e.Attempts, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.ID, e.WorkspaceID, e.AggregateID, e.Payload = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(agg), payload
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s PublishingStore) MarkOutboxProcessed(ctx context.Context, tx uow.Tx, id identity.ID, now time.Time) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `UPDATE outbox_events SET processed_at=$2, attempts=attempts+1 WHERE id=$1`, id.String(), now)
	return err
}

func (s PublishingStore) DeferOutbox(ctx context.Context, tx uow.Tx, id identity.ID, until time.Time) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `UPDATE outbox_events SET available_at=$2, attempts=attempts+1 WHERE id=$1`, id.String(), until)
	return err
}

// SetDestinationRef changes where a destination's secret is read from.
func (s PublishingStore) SetDestinationRef(ctx context.Context, tx uow.Tx, ws, id identity.ID, ref string) error {
	q, err := s.DB.q(tx)
	if err != nil {
		return err
	}
	tag, err := q.Exec(ctx, `UPDATE destinations SET config_ref=NULLIF($3,'') WHERE workspace_id=$1 AND id=$2`, ws.String(), id.String(), ref)
	if err == nil && tag.RowsAffected() == 0 {
		return publishing.ErrDestinationNotFound
	}
	return err
}

// NextDue is when the earliest queued, waiting or expired-lease operation is
// due. It lets the worker sleep until then instead of polling often.
func (s PublishingStore) NextDue(ctx context.Context) (time.Time, bool, error) {
	var due *time.Time
	err := s.DB.Pool.QueryRow(ctx, `SELECT min(CASE WHEN status = 'running' THEN lease_expires_at
			ELSE COALESCE(next_attempt_at, created_at) END)
		FROM publication_operations
		WHERE status IN ('queued','retry_wait','needs_reconciliation','running')`).Scan(&due)
	if err != nil || due == nil {
		return time.Time{}, false, err
	}
	return *due, true, nil
}
