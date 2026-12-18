package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
)

// DeliveryStore implements plugins.DeliveryStore.
type DeliveryStore struct{ DB *DB }

// Subscribed lists enabled plugins whose manifest listens for event.
func (s DeliveryStore) Subscribed(ctx context.Context, ws identity.ID, event string) ([]plugins.Plugin, error) {
	rows, err := s.DB.read(ctx).Query(ctx, `SELECT `+pluginCols+` FROM plugins
		WHERE workspace_id=$1 AND status='enabled' AND manifest->'events' ? $2 ORDER BY name`, ws.String(), event)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plugins.Plugin
	for rows.Next() {
		p, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Enqueue inserts d, or does nothing if the plugin already has this event.
func (s DeliveryStore) Enqueue(ctx context.Context, d plugins.Delivery) (bool, error) {
	tag, err := s.DB.read(ctx).Exec(ctx, `INSERT INTO webhook_deliveries
		(id, workspace_id, plugin_id, event_id, event, payload, status, attempts, next_attempt_at, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,'pending',0,$7,$8) ON CONFLICT (plugin_id, event_id) DO NOTHING`,
		d.ID.String(), d.WorkspaceID.String(), d.PluginID.String(), d.EventID.String(), d.Event, []byte(d.Payload),
		d.NextAttemptAt, d.CreatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s DeliveryStore) Claim(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]plugins.Delivery, error) {
	rows, err := s.DB.read(ctx).Query(ctx, `WITH due AS (
			SELECT id FROM webhook_deliveries WHERE status='pending' AND next_attempt_at <= $1
			ORDER BY next_attempt_at, id LIMIT $2 FOR UPDATE SKIP LOCKED)
		UPDATE webhook_deliveries d SET attempts = d.attempts + 1, next_attempt_at = $3
		FROM due WHERE d.id = due.id
		RETURNING d.id, d.workspace_id, d.plugin_id, d.event_id, d.event, d.payload, d.attempts, d.next_attempt_at, d.created_at`,
		now, limit, now.Add(lease))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plugins.Delivery
	for rows.Next() {
		var d plugins.Delivery
		var id, ws, pl, ev string
		var payload []byte
		if err := rows.Scan(&id, &ws, &pl, &ev, &d.Event, &payload, &d.Attempts, &d.NextAttemptAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.ID, d.WorkspaceID, d.PluginID, d.EventID = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(pl), identity.MustParse(ev)
		d.Payload, d.Status = payload, plugins.DeliveryPending
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s DeliveryStore) Finish(ctx context.Context, id identity.ID, status string, next time.Time, httpStatus int, errText string, now time.Time) error {
	var st *int
	if httpStatus != 0 {
		st = &httpStatus
	}
	_, err := s.DB.read(ctx).Exec(ctx, `UPDATE webhook_deliveries SET status=$2, next_attempt_at=$3, last_status=$4, last_error=$5,
		finished_at = CASE WHEN $2 = 'pending' THEN NULL ELSE $6::timestamptz END
		WHERE id=$1 AND status='pending'`, id.String(), status, next, st, errText, now)
	return err
}

func (s DeliveryStore) Release(ctx context.Context, id identity.ID, next time.Time) error {
	_, err := s.DB.read(ctx).Exec(ctx, `UPDATE webhook_deliveries SET attempts = GREATEST(attempts - 1, 0), next_attempt_at=$2
		WHERE id=$1 AND status='pending'`, id.String(), next)
	return err
}

func (s DeliveryStore) NextDue(ctx context.Context) (time.Time, bool, error) {
	var t time.Time
	err := s.DB.read(ctx).QueryRow(ctx, `SELECT next_attempt_at FROM webhook_deliveries WHERE status='pending'
		ORDER BY next_attempt_at LIMIT 1`).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return t.UTC(), err == nil, err
}
