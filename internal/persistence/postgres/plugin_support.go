package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
)

// SiteKeys keeps values the public blog serves (see migration 000022).
type SiteKeys struct{ Pool *pgxpool.Pool }

// Put stores or replaces a value.
func (k SiteKeys) Put(ctx context.Context, ws identity.ID, name, value string) error {
	_, err := k.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value = EXCLUDED.value`, ws.String(), name, value)
	return err
}

// Delete removes a value.
func (k SiteKeys) Delete(ctx context.Context, ws identity.ID, name string) error {
	_, err := k.Pool.Exec(ctx, `DELETE FROM site_keys WHERE workspace_id=$1 AND name=$2`, ws.String(), name)
	return err
}

// Value reads a value; ok is false when there is none.
func (k SiteKeys) Value(ctx context.Context, ws, name string) (string, bool, error) {
	var v string
	err := k.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, ws, name).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// Posts finds the post behind a publication, for the bundled plugins that
// announce it.
type Posts struct{ Pool *pgxpool.Pool }

// Post implements plugins.PostLookup.
func (p Posts) Post(ctx context.Context, ws, publication identity.ID) (plugins.Post, bool, error) {
	var out plugins.Post
	err := p.Pool.QueryRow(ctx, `SELECT a.title, COALESCE(pub.remote_url, ''), d.kind
		FROM publications pub
		JOIN content_assets a ON a.workspace_id = pub.workspace_id AND a.id = pub.asset_id
		JOIN destinations d ON d.workspace_id = pub.workspace_id AND d.id = pub.destination_id
		WHERE pub.workspace_id = $1 AND pub.id = $2`, ws.String(), publication.String()).Scan(&out.Title, &out.URL, &out.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return plugins.Post{}, false, nil
	}
	return out, err == nil, err
}
