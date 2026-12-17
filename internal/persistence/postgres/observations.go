package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type ObservationRepo struct{ DB *DB }

const obsCols = `id, workspace_id, source_id, asset_id, observed_token, source_hash, location, parse_status, outcome,
	revision_id, parser_version, observed_at, received_at, details, payload`

func scanObservation(r rowScanner) (content.Observation, error) {
	var (
		o                      content.Observation
		id, ws, sid, aid, outc string
		loc                    *string
		rev                    *string
		pv                     *int
		observed, received     time.Time
	)
	if err := r.Scan(&id, &ws, &sid, &aid, &o.Token, &o.SourceHash, &loc, &o.ParseStatus, &outc, &rev, &pv,
		&observed, &received, &o.Details, &o.Payload); err != nil {
		return o, err
	}
	o.ID, o.WorkspaceID, o.SourceID, o.AssetID = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(sid), identity.MustParse(aid)
	o.Outcome = content.ObservationOutcome(outc)
	o.RevisionID = optID(rev)
	if loc != nil {
		o.Location = *loc
	}
	if pv != nil {
		o.ParserVersion = *pv
	}
	o.ObservedAt, o.ReceivedAt = observed.UTC(), received.UTC()
	return o, nil
}

func (r ObservationRepo) Create(ctx context.Context, tx uow.Tx, o content.Observation) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	var loc *string
	if o.Location != "" {
		loc = &o.Location
	}
	details := o.Details
	if len(details) == 0 {
		details = []byte(`{}`)
	}
	_, err = t.Exec(ctx, `INSERT INTO source_observations (`+obsCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		o.ID.String(), o.WorkspaceID.String(), o.SourceID.String(), o.AssetID.String(), o.Token, o.SourceHash, loc,
		o.ParseStatus, string(o.Outcome), optStr(o.RevisionID), o.ParserVersion, o.ObservedAt, o.ReceivedAt, details, o.Payload)
	return err
}

func (r ObservationRepo) GetByToken(ctx context.Context, tx uow.Tx, ws, sid identity.ID, token string) (content.Observation, bool, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return content.Observation{}, false, err
	}
	o, err := scanObservation(q.QueryRow(ctx, `SELECT `+obsCols+` FROM source_observations
		WHERE workspace_id=$1 AND source_id=$2 AND observed_token=$3`, ws.String(), sid.String(), token))
	if errors.Is(err, pgx.ErrNoRows) {
		return o, false, nil
	}
	return o, err == nil, err
}

func (r ObservationRepo) List(ctx context.Context, ws, sid identity.ID, afterID string, limit int) ([]content.Observation, error) {
	rows, err := r.DB.read(ctx).Query(ctx, `SELECT `+obsCols+` FROM source_observations
		WHERE workspace_id=$1 AND source_id=$2 AND id > $3 ORDER BY id LIMIT $4`, ws.String(), sid.String(), afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []content.Observation{}
	for rows.Next() {
		o, err := scanObservation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
