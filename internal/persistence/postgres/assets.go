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

type AssetRepo struct{ DB *DB }

const assetCols = `id, workspace_id, content_type, title, slug, status, head_revision_id, version, created_at, updated_at`

type rowScanner interface{ Scan(...any) error }

func scanAsset(r rowScanner) (content.Asset, error) {
	var (
		a                content.Asset
		id, ws           string
		slug, head       *string
		status           string
		created, updated time.Time
	)
	if err := r.Scan(&id, &ws, &a.Type, &a.Title, &slug, &status, &head, &a.Version, &created, &updated); err != nil {
		return a, err
	}
	var err error
	if a.ID, err = identity.Parse(id); err != nil {
		return a, err
	}
	if a.WorkspaceID, err = identity.Parse(ws); err != nil {
		return a, err
	}
	if slug != nil {
		a.Slug = *slug
	}
	if head != nil {
		h, err := identity.Parse(*head)
		if err != nil {
			return a, err
		}
		a.HeadRevisionID = &h
	}
	a.Status = content.AssetStatus(status)
	a.CreatedAt, a.UpdatedAt = created.UTC(), updated.UTC()
	return a, nil
}

func (r AssetRepo) Get(ctx context.Context, ws, id identity.ID) (content.Asset, error) {
	a, err := scanAsset(r.DB.read(ctx).QueryRow(ctx,
		`SELECT `+assetCols+` FROM content_assets WHERE workspace_id=$1 AND id=$2 AND deleted_at IS NULL`,
		ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, content.ErrAssetNotFound
	}
	return a, err
}

func (r AssetRepo) List(ctx context.Context, ws identity.ID, limit int) ([]content.Asset, error) {
	rows, err := r.DB.read(ctx).Query(ctx, `SELECT `+assetCols+` FROM content_assets
		WHERE workspace_id=$1 AND deleted_at IS NULL ORDER BY updated_at DESC, id DESC LIMIT $2`, ws.String(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []content.Asset
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (r AssetRepo) GetForUpdate(ctx context.Context, tx uow.Tx, ws, id identity.ID) (content.Asset, error) {
	t, err := unwrap(tx)
	if err != nil {
		return content.Asset{}, err
	}
	a, err := scanAsset(t.QueryRow(ctx,
		`SELECT `+assetCols+` FROM content_assets WHERE workspace_id=$1 AND id=$2 AND deleted_at IS NULL FOR UPDATE`,
		ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, content.ErrAssetNotFound
	}
	return a, err
}

func (r AssetRepo) Create(ctx context.Context, tx uow.Tx, a content.Asset) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	var slug, head *string
	if a.Slug != "" {
		slug = &a.Slug
	}
	if a.HeadRevisionID != nil {
		s := a.HeadRevisionID.String()
		head = &s
	}
	_, err = t.Exec(ctx, `INSERT INTO content_assets
		(id, workspace_id, content_type, title, slug, status, head_revision_id, version, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		a.ID.String(), a.WorkspaceID.String(), a.Type, a.Title, slug, string(a.Status), head, a.Version, a.CreatedAt, a.UpdatedAt)
	if pe := pgErr(err); pe != nil && pe.Code == "23505" && pe.ConstraintName == "content_assets_slug_uq" {
		return content.ErrSlugConflict
	}
	return err
}

func (r AssetRepo) UpdateHead(ctx context.Context, tx uow.Tx, ws, assetID identity.ID, expectedVersion int64, revisionID identity.ID, now time.Time) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	tag, err := t.Exec(ctx, `UPDATE content_assets
		SET head_revision_id=$4, version=version+1, updated_at=$5
		WHERE workspace_id=$1 AND id=$2 AND version=$3 AND deleted_at IS NULL`,
		ws.String(), assetID.String(), expectedVersion, revisionID.String(), now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return content.ErrStaleVersion
	}
	return nil
}
