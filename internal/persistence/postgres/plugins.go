package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/uow"
)

// PluginStore implements plugins.Store.
type PluginStore struct{ DB *DB }

const pluginCols = `id, workspace_id, name, version, base_url, manifest, requested_scopes, approved_scopes, status,
	destination_kind, secret_ref, installed_by_type, installed_by_id, created_at, updated_at`

func scanPlugin(r rowScanner) (plugins.Plugin, error) {
	var p plugins.Plugin
	var id, ws, status string
	var kind, ref *string
	if err := r.Scan(&id, &ws, &p.Name, &p.Version, &p.BaseURL, &p.Manifest, &p.RequestedScopes, &p.ApprovedScopes,
		&status, &kind, &ref, &p.InstalledByType, &p.InstalledByID, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return p, err
	}
	p.ID, p.WorkspaceID, p.Status = identity.MustParse(id), identity.MustParse(ws), plugins.Status(status)
	p.DestinationKind, p.SecretRef = deref(kind), deref(ref)
	p.CreatedAt, p.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	return p, nil
}

func (s PluginStore) Create(ctx context.Context, tx uow.Tx, p plugins.Plugin) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `INSERT INTO plugins (`+pluginCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		p.ID.String(), p.WorkspaceID.String(), p.Name, p.Version, p.BaseURL, []byte(p.Manifest), p.RequestedScopes,
		p.ApprovedScopes, string(p.Status), nz(p.DestinationKind), nz(p.SecretRef), p.InstalledByType, p.InstalledByID,
		p.CreatedAt, p.UpdatedAt)
	if pe := pgErr(err); pe != nil && pe.Code == "23505" {
		return plugins.ErrExists
	}
	return err
}

func (s PluginStore) Get(ctx context.Context, tx uow.Tx, ws, id identity.ID) (plugins.Plugin, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return plugins.Plugin{}, err
	}
	p, err := scanPlugin(q.QueryRow(ctx, `SELECT `+pluginCols+` FROM plugins WHERE workspace_id=$1 AND id=$2`, ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, plugins.ErrNotFound
	}
	return p, err
}

func (s PluginStore) List(ctx context.Context, ws identity.ID) ([]plugins.Plugin, error) {
	rows, err := s.DB.read(ctx).Query(ctx, `SELECT `+pluginCols+` FROM plugins WHERE workspace_id=$1 ORDER BY name`, ws.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []plugins.Plugin{}
	for rows.Next() {
		p, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s PluginStore) Update(ctx context.Context, tx uow.Tx, p plugins.Plugin) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	tag, err := t.Exec(ctx, `UPDATE plugins SET version=$3, manifest=$4, requested_scopes=$5, approved_scopes=$6, status=$7,
		destination_kind=$8, secret_ref=$9, updated_at=$10 WHERE workspace_id=$1 AND id=$2`,
		p.WorkspaceID.String(), p.ID.String(), p.Version, []byte(p.Manifest), p.RequestedScopes, p.ApprovedScopes,
		string(p.Status), nz(p.DestinationKind), nz(p.SecretRef), p.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return plugins.ErrNotFound
	}
	return nil
}

func (s PluginStore) Delete(ctx context.Context, tx uow.Tx, ws, id identity.ID) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	tag, err := t.Exec(ctx, `DELETE FROM plugins WHERE workspace_id=$1 AND id=$2`, ws.String(), id.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return plugins.ErrNotFound
	}
	return nil
}

func (s PluginStore) ByDestinationKind(ctx context.Context, tx uow.Tx, ws identity.ID, kind string) (plugins.Plugin, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return plugins.Plugin{}, err
	}
	p, err := scanPlugin(q.QueryRow(ctx, `SELECT `+pluginCols+` FROM plugins WHERE workspace_id=$1 AND destination_kind=$2`, ws.String(), kind))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, plugins.ErrNotFound
	}
	return p, err
}

func (s PluginStore) DestinationCount(ctx context.Context, tx uow.Tx, ws identity.ID, kind string) (int, error) {
	q, err := s.DB.q(tx)
	if err != nil {
		return 0, err
	}
	var n int
	err = q.QueryRow(ctx, `SELECT count(*) FROM destinations WHERE workspace_id=$1 AND kind=$2`, ws.String(), kind).Scan(&n)
	return n, err
}
