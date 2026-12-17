package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type RevisionRepo struct{ DB *DB }

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return []byte(b)
}

func (r RevisionRepo) Create(ctx context.Context, tx uow.Tx, rev content.Revision) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	doc, err := json.Marshal(rev.Document)
	if err != nil {
		return err
	}
	var raw any
	if len(rev.Original.RawBytes) > 0 {
		raw = rev.Original.RawBytes
	}
	if _, err = t.Exec(ctx, `INSERT INTO content_revisions
		(id, workspace_id, asset_id, sequence, schema_version, canonicalization_version, document,
		 original_format, original_raw, original_frontmatter, original_metadata,
		 source_hash, content_hash, created_by_type, created_by_id, message, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
		rev.ID.String(), rev.WorkspaceID.String(), rev.AssetID.String(), rev.Sequence, rev.SchemaVersion,
		rev.CanonicalizationVer, doc, string(rev.Original.Format), raw,
		nullJSON(rev.Original.Frontmatter), nullJSON(rev.Original.SourceMetadata),
		rev.SourceHash, rev.ContentHash, rev.CreatedBy.Type, rev.CreatedBy.ID, rev.Message, rev.CreatedAt); err != nil {
		return err
	}
	return r.AddParents(ctx, tx, rev.WorkspaceID, rev.AssetID, rev.ID, rev.Parents)
}

// AddParents inserts parent edges. Edges are insert-only; the database rejects
// parents from another asset or workspace via composite foreign keys.
func (r RevisionRepo) AddParents(ctx context.Context, tx uow.Tx, ws, assetID, revisionID identity.ID, parents []identity.ID) error {
	t, err := unwrap(tx)
	if err != nil {
		return err
	}
	for _, p := range parents {
		if _, err := t.Exec(ctx, `INSERT INTO content_revision_parents
			(workspace_id, asset_id, revision_id, parent_id) VALUES ($1,$2,$3,$4)`,
			ws.String(), assetID.String(), revisionID.String(), p.String()); err != nil {
			if pe := pgErr(err); pe != nil && (pe.Code == "23503" || pe.Code == "23505" || pe.Code == "23514") {
				return fmt.Errorf("%w: %s", content.ErrParentInvalid, pe.Message)
			}
			return err
		}
	}
	return nil
}

func (r RevisionRepo) parents(ctx context.Context, assetID identity.ID, revIDs []string) (map[string][]identity.ID, error) {
	out := map[string][]identity.ID{}
	rows, err := r.DB.read(ctx).Query(ctx, `SELECT revision_id, parent_id FROM content_revision_parents
		WHERE asset_id=$1 AND revision_id = ANY($2) ORDER BY revision_id, parent_id`, assetID.String(), revIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid, pid string
		if err := rows.Scan(&rid, &pid); err != nil {
			return nil, err
		}
		p, err := identity.Parse(pid)
		if err != nil {
			return nil, err
		}
		out[rid] = append(out[rid], p)
	}
	return out, rows.Err()
}

func (r RevisionRepo) Get(ctx context.Context, ws, assetID, revID identity.ID) (content.Revision, error) {
	var (
		rev           content.Revision
		id, wsID, aID string
		doc           []byte
		format        string
		raw, fm, md   []byte
		srcHash       *string
		createdAt     time.Time
	)
	err := r.DB.read(ctx).QueryRow(ctx, `SELECT id, workspace_id, asset_id, sequence, schema_version,
		canonicalization_version, document, original_format, original_raw, original_frontmatter,
		original_metadata, source_hash, content_hash, created_by_type, created_by_id, message, created_at
		FROM content_revisions WHERE workspace_id=$1 AND asset_id=$2 AND id=$3`,
		ws.String(), assetID.String(), revID.String()).
		Scan(&id, &wsID, &aID, &rev.Sequence, &rev.SchemaVersion, &rev.CanonicalizationVer, &doc,
			&format, &raw, &fm, &md, &srcHash, &rev.ContentHash, &rev.CreatedBy.Type, &rev.CreatedBy.ID,
			&rev.Message, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return rev, content.ErrRevisionNotFound
	}
	if err != nil {
		return rev, err
	}
	rev.ID, rev.WorkspaceID, rev.AssetID = identity.MustParse(id), identity.MustParse(wsID), identity.MustParse(aID)
	if err := json.Unmarshal(doc, &rev.Document); err != nil {
		return rev, fmt.Errorf("decode stored document: %w", err)
	}
	if rev.Document.Blocks == nil {
		rev.Document.Blocks = []content.Block{}
	}
	rev.Original = content.OriginalRepresentation{
		Format: content.SourceFormat(format), RawBytes: raw, Frontmatter: fm, SourceMetadata: md,
	}
	rev.SourceHash = srcHash
	rev.CreatedAt = createdAt.UTC()
	ps, err := r.parents(ctx, assetID, []string{id})
	if err != nil {
		return rev, err
	}
	rev.Parents = ps[id]
	if rev.Parents == nil {
		rev.Parents = []identity.ID{}
	}
	return rev, nil
}

func (r RevisionRepo) List(ctx context.Context, ws, assetID identity.ID, after int64, limit int) ([]content.RevisionSummary, error) {
	rows, err := r.DB.read(ctx).Query(ctx, `SELECT id, asset_id, sequence, schema_version, canonicalization_version,
		source_hash, content_hash, created_by_type, created_by_id, message, created_at
		FROM content_revisions WHERE workspace_id=$1 AND asset_id=$2 AND sequence > $3
		ORDER BY sequence ASC LIMIT $4`, ws.String(), assetID.String(), after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []content.RevisionSummary
	var ids []string
	for rows.Next() {
		var s content.RevisionSummary
		var id, aid string
		var at time.Time
		if err := rows.Scan(&id, &aid, &s.Sequence, &s.SchemaVersion, &s.CanonicalizationVer, &s.SourceHash,
			&s.ContentHash, &s.CreatedBy.Type, &s.CreatedBy.ID, &s.Message, &at); err != nil {
			return nil, err
		}
		s.ID, s.AssetID, s.CreatedAt = identity.MustParse(id), identity.MustParse(aid), at.UTC()
		out = append(out, s)
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []content.RevisionSummary{}, nil
	}
	ps, err := r.parents(ctx, assetID, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Parents = ps[ids[i]]
		if out[i].Parents == nil {
			out[i].Parents = []identity.ID{}
		}
	}
	return out, nil
}

func (r RevisionRepo) NextSequence(ctx context.Context, tx uow.Tx, assetID identity.ID) (int64, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return 0, err
	}
	var n int64
	err = q.QueryRow(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM content_revisions WHERE asset_id=$1`, assetID.String()).Scan(&n)
	return n, err
}

func (r RevisionRepo) ExistsAll(ctx context.Context, tx uow.Tx, ws, assetID identity.ID, ids []identity.ID) (bool, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return false, err
	}
	strs := make([]string, len(ids))
	for i, id := range ids {
		strs[i] = id.String()
	}
	var n int
	err = q.QueryRow(ctx, `SELECT count(DISTINCT id) FROM content_revisions
		WHERE workspace_id=$1 AND asset_id=$2 AND id = ANY($3)`, ws.String(), assetID.String(), strs).Scan(&n)
	if err != nil {
		return false, err
	}
	distinct := map[identity.ID]struct{}{}
	for _, id := range ids {
		distinct[id] = struct{}{}
	}
	return n == len(distinct), nil
}

// IsAncestor walks parent edges with a set-based recursive CTE (UNION, not
// UNION ALL), so it terminates even if the graph were ever corrupted into a cycle.
func (r RevisionRepo) IsAncestor(ctx context.Context, tx uow.Tx, ws, assetID, ancestor, descendant identity.ID) (bool, error) {
	q, err := r.DB.q(tx)
	if err != nil {
		return false, err
	}
	var ok bool
	err = q.QueryRow(ctx, `WITH RECURSIVE anc(id) AS (
			SELECT parent_id FROM content_revision_parents
			 WHERE workspace_id=$1 AND asset_id=$2 AND revision_id=$4
			UNION
			SELECT p.parent_id FROM content_revision_parents p JOIN anc a ON p.revision_id = a.id
			 WHERE p.workspace_id=$1 AND p.asset_id=$2
		) SELECT EXISTS (SELECT 1 FROM anc WHERE id=$3)`,
		ws.String(), assetID.String(), ancestor.String(), descendant.String()).Scan(&ok)
	return ok, err
}
