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

type SourceRepo struct{ DB *DB }

const sourceCols = `id, workspace_id, asset_id, kind, provider, external_account, external_id, location,
	authority_mode, write_enabled, last_observed_hash, last_observed_at, created_at, updated_at,
	last_observed_token, last_synced_revision_id`

func scanSource(r rowScanner) (content.Source, error) {
	var (
		s                     content.Source
		id, ws, aid, kind, am string
		loc                   *string
		created, updated      time.Time
		synced                *string
	)
	if err := r.Scan(&id, &ws, &aid, &kind, &s.Provider, &s.ExternalAccount, &s.ExternalID, &loc, &am,
		&s.WriteEnabled, &s.LastObservedHash, &s.LastObservedAt, &created, &updated, &s.LastObservedToken, &synced); err != nil {
		return s, err
	}
	s.ID, s.WorkspaceID, s.AssetID = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(aid)
	s.Kind, s.Authority = content.SourceKind(kind), content.AuthorityMode(am)
	if loc != nil {
		s.Location = *loc
	}
	s.CreatedAt, s.UpdatedAt = created.UTC(), updated.UTC()
	if synced != nil {
		id := identity.MustParse(*synced)
		s.LastSyncedRevisionID = &id
	}
	return s, nil
}

func (r SourceRepo) Create(ctx context.Context, tx uow.Tx, s content.Source) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	var loc *string
	if s.Location != "" {
		loc = &s.Location
	}
	_, err = t.Exec(ctx, `INSERT INTO content_sources (`+sourceCols+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		s.ID.String(), s.WorkspaceID.String(), s.AssetID.String(), string(s.Kind), s.Provider, s.ExternalAccount,
		s.ExternalID, loc, string(s.Authority), s.WriteEnabled, s.LastObservedHash, s.LastObservedAt, s.CreatedAt, s.UpdatedAt,
		s.LastObservedToken, optStr(s.LastSyncedRevisionID))
	if pe := pgErr(err); pe != nil && pe.Code == "23505" {
		return content.ErrSourceAlreadyBound
	}
	return err
}

func (r SourceRepo) Get(ctx context.Context, tx uow.Tx, ws, id identity.ID) (content.Source, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return content.Source{}, err
	}
	s, err := scanSource(q.QueryRow(ctx, `SELECT `+sourceCols+` FROM content_sources WHERE workspace_id=$1 AND id=$2`,
		ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return s, content.ErrSourceNotFound
	}
	return s, err
}

func (r SourceRepo) ListByAsset(ctx context.Context, ws, assetID identity.ID) ([]content.Source, error) {
	rows, err := r.DB.read(ctx).Query(ctx, `SELECT `+sourceCols+` FROM content_sources
		WHERE workspace_id=$1 AND asset_id=$2 ORDER BY id`, ws.String(), assetID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []content.Source{}
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r SourceRepo) Update(ctx context.Context, tx uow.Tx, s content.Source) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	var loc *string
	if s.Location != "" {
		loc = &s.Location
	}
	tag, err := t.Exec(ctx, `UPDATE content_sources SET location=$3, authority_mode=$4, write_enabled=$5, updated_at=$6,
		last_observed_hash=$7, last_observed_at=$8, last_observed_token=$9, last_synced_revision_id=$10
		WHERE workspace_id=$1 AND id=$2`, s.WorkspaceID.String(), s.ID.String(), loc, string(s.Authority), s.WriteEnabled, s.UpdatedAt,
		s.LastObservedHash, s.LastObservedAt, s.LastObservedToken, optStr(s.LastSyncedRevisionID))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return content.ErrSourceNotFound
	}
	return nil
}

func (r SourceRepo) findOne(ctx context.Context, tx uow.Tx, where string, args ...any) (content.Source, bool, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return content.Source{}, false, err
	}
	s, err := scanSource(q.QueryRow(ctx, `SELECT `+sourceCols+` FROM content_sources WHERE `+where+` ORDER BY id LIMIT 1`, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return s, false, nil
	}
	return s, err == nil, err
}

func (r SourceRepo) FindByExternal(ctx context.Context, tx uow.Tx, ws identity.ID, kind content.SourceKind, provider, account, ext string) (content.Source, bool, error) {
	return r.findOne(ctx, tx, `workspace_id=$1 AND kind=$2 AND provider=$3 AND external_account=$4 AND external_id=$5`,
		ws.String(), string(kind), provider, account, ext)
}

func (r SourceRepo) FindByLocation(ctx context.Context, tx uow.Tx, ws identity.ID, kind content.SourceKind, provider, account, loc string) (content.Source, bool, error) {
	return r.findOne(ctx, tx, `workspace_id=$1 AND kind=$2 AND provider=$3 AND external_account=$4 AND location=$5`,
		ws.String(), string(kind), provider, account, loc)
}

func (r SourceRepo) FindByHash(ctx context.Context, tx uow.Tx, ws identity.ID, kind content.SourceKind, provider, account, hash string) ([]content.Source, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT `+sourceCols+` FROM content_sources
		WHERE workspace_id=$1 AND kind=$2 AND provider=$3 AND external_account=$4 AND last_observed_hash=$5
		ORDER BY id LIMIT 20`, ws.String(), string(kind), provider, account, hash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []content.Source{}
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
