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

type ConflictRepo struct{ DB *DB }

const conflictCols = `id, workspace_id, asset_id, base_revision_id, candidate_revision_id, competing_revision_id,
	source_id, status, resolution_revision_id, detected_at, resolved_at`

func optID(s *string) *identity.ID {
	if s == nil {
		return nil
	}
	id := identity.MustParse(*s)
	return &id
}

func optStr(id *identity.ID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func scanConflict(r rowScanner) (content.Conflict, error) {
	var (
		c                       content.Conflict
		id, ws, aid, base, cand string
		comp, src, res          *string
		status                  string
		detected                time.Time
		resolvedAt              *time.Time
	)
	if err := r.Scan(&id, &ws, &aid, &base, &cand, &comp, &src, &status, &res, &detected, &resolvedAt); err != nil {
		return c, err
	}
	c.ID, c.WorkspaceID, c.AssetID = identity.MustParse(id), identity.MustParse(ws), identity.MustParse(aid)
	c.BaseRevisionID, c.CandidateRevisionID = identity.MustParse(base), identity.MustParse(cand)
	c.CompetingRevisionID, c.SourceID, c.ResolutionRevisionID = optID(comp), optID(src), optID(res)
	c.Status, c.DetectedAt = content.ConflictStatus(status), detected.UTC()
	if resolvedAt != nil {
		t := resolvedAt.UTC()
		c.ResolvedAt = &t
	}
	return c, nil
}

func (r ConflictRepo) Create(ctx context.Context, tx uow.Tx, c content.Conflict) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	_, err = t.Exec(ctx, `INSERT INTO content_conflicts (`+conflictCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		c.ID.String(), c.WorkspaceID.String(), c.AssetID.String(), c.BaseRevisionID.String(), c.CandidateRevisionID.String(),
		optStr(c.CompetingRevisionID), optStr(c.SourceID), string(c.Status), optStr(c.ResolutionRevisionID), c.DetectedAt, c.ResolvedAt)
	return err
}

func (r ConflictRepo) Get(ctx context.Context, ws, id identity.ID) (content.Conflict, error) {
	c, err := scanConflict(r.DB.read(ctx).QueryRow(ctx, `SELECT `+conflictCols+` FROM content_conflicts WHERE workspace_id=$1 AND id=$2`,
		ws.String(), id.String()))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, content.ErrConflictNotFound
	}
	return c, err
}

func (r ConflictRepo) List(ctx context.Context, ws, assetID identity.ID, status content.ConflictStatus, afterID string, limit int) ([]content.Conflict, error) {
	rows, err := r.DB.read(ctx).Query(ctx, `SELECT `+conflictCols+` FROM content_conflicts
		WHERE workspace_id=$1 AND asset_id=$2 AND ($3 = '' OR status=$3) AND id > $4
		ORDER BY id LIMIT $5`, ws.String(), assetID.String(), string(status), afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []content.Conflict{}
	for rows.Next() {
		c, err := scanConflict(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r ConflictRepo) Resolve(ctx context.Context, tx uow.Tx, ws, id identity.ID, status content.ConflictStatus, res *identity.ID, now time.Time) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	tag, err := t.Exec(ctx, `UPDATE content_conflicts SET status=$3, resolution_revision_id=$4, resolved_at=$5
		WHERE workspace_id=$1 AND id=$2 AND status='open'`, ws.String(), id.String(), string(status), optStr(res), now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := t.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM content_conflicts WHERE workspace_id=$1 AND id=$2)`,
			ws.String(), id.String()).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return content.ErrConflictNotFound
		}
		return content.ErrConflictNotOpen
	}
	return nil
}
