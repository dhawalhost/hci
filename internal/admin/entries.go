package admin

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// PostList reads the editor's post list from the database.
type PostList struct{ Pool *pgxpool.Pool }

// Entries returns the newest 200 posts with how each stands at each destination.
func (s PostList) Entries(ctx context.Context, ws identity.ID) ([]Entry, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT a.id, COALESCE(NULLIF(r.document->'metadata'->>'title',''), a.title), COALESCE(a.slug,''), COALESCE(r.sequence,0), COALESCE(r.document->'metadata'->>'cover',''), a.updated_at,
		       d.kind, p.status, p.delivered_revision_id IS DISTINCT FROM a.head_revision_id AND p.remote_content_id IS NOT NULL,
		       EXISTS (SELECT 1 FROM newsletter_issues i WHERE i.workspace_id=a.workspace_id AND (i.asset_id=a.id
		               OR i.post_id IN (SELECT m.remote_content_id FROM publications m WHERE m.workspace_id=a.workspace_id AND m.asset_id=a.id)))
		       , COALESCE((SELECT d2.sequence FROM content_revisions d2 WHERE d2.asset_id=a.id AND d2.id=p.delivered_revision_id),0),
		       COALESCE(a.head_revision_id::text,''), COALESCE(d.id::text,''), COALESCE(p.remote_url,''), COALESCE(p.draft AND p.remote_content_id IS NOT NULL, false)
		       , COALESCE(r.document->'metadata'->>'kind','')='page', sp.publish_at, COALESCE(sp.destinations,'{}'), COALESCE(sp.email,false)
		       , COALESCE(r.document->'metadata'->'authors','[]')
		       , COALESCE(r.document->'metadata'->'tags','[]'), COALESCE(r.document->'metadata'->'access','[]')
		FROM (SELECT * FROM content_assets WHERE workspace_id=$1 AND deleted_at IS NULL ORDER BY updated_at DESC, id DESC LIMIT 200) a
		LEFT JOIN content_revisions r ON r.workspace_id=a.workspace_id AND r.id=a.head_revision_id
		LEFT JOIN scheduled_posts sp ON sp.workspace_id=a.workspace_id AND sp.asset_id=a.id AND sp.problem=''
		LEFT JOIN publications p ON p.workspace_id=a.workspace_id AND p.asset_id=a.id
		LEFT JOIN destinations d ON d.workspace_id=p.workspace_id AND d.id=p.destination_id
		ORDER BY a.updated_at DESC, a.id DESC, d.kind`, ws.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var (
			e            Entry
			id           string
			kind, status *string
			behind       *bool
			live         int64
			dest, remote string
			draft        bool
		)
		if err := rows.Scan(&id, &e.Title, &e.Slug, &e.Version, &e.Cover, &e.Updated, &kind, &status, &behind, &e.Emailed, &live,
			&e.Head, &dest, &remote, &draft, &e.Page, &e.At, &e.For, &e.Mailed, &e.Authors, &e.Tags, &e.Access); err != nil {
			return nil, err
		}
		if e.ID, err = identity.Parse(id); err != nil {
			return nil, err
		}
		e.Updated = e.Updated.UTC()
		if len(out) == 0 || out[len(out)-1].ID != e.ID {
			out = append(out, e)
		}
		if kind != nil && status != nil {
			name := *kind
			if n := destinationNames[name]; n != "" {
				name = n
			}
			last := &out[len(out)-1]
			last.States = append(last.States, State{ID: dest, URL: remote, Draft: draft, Destination: name, Status: publishing.PublicationStatus(*status),
				Behind: behind != nil && *behind, Live: live})
		}
	}
	return out, rows.Err()
}
