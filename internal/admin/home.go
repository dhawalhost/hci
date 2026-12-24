package admin

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// Todo is one thing waiting for the owner.
type Todo struct{ Kind, ID, Asset, Title, What, URL string }

type homePage struct {
	Todo  []Todo
	Board *board
}

// Todo lists what waits for a decision: requests, conflicts, failed publishing.
func (q Queries) Todo(ctx context.Context, ws identity.ID) ([]Todo, error) {
	rows, err := q.Pool.Query(ctx, `
		SELECT 'approval', x.id, a.id, `+titleOf+`, x.created_at FROM publication_requests x
		  JOIN content_assets a ON a.workspace_id=x.workspace_id AND a.id=x.asset_id
		  WHERE x.workspace_id=$1 AND x.status='pending'
		UNION ALL
		SELECT 'conflict', c.id, a.id, `+titleOf+`, c.detected_at FROM content_conflicts c
		  JOIN content_assets a ON a.workspace_id=c.workspace_id AND a.id=c.asset_id
		  WHERE c.workspace_id=$1 AND c.status='open'
		UNION ALL
		SELECT p.status, a.id, a.id, `+titleOf+`, p.updated_at FROM publications p
		  JOIN content_assets a ON a.workspace_id=p.workspace_id AND a.id=p.asset_id
		  WHERE p.workspace_id=$1 AND p.status IN ('failed','unknown','out_of_sync') AND a.deleted_at IS NULL
		UNION ALL
		SELECT 'comment', o.id, '', o.title, max(c.created_at) FROM comments c
		  JOIN owned_blog_posts o ON o.workspace_id=c.workspace_id AND o.id=c.post_id
		  WHERE c.workspace_id=$1 AND NOT c.approved GROUP BY o.id, o.title
		UNION ALL
		SELECT 'schedule', a.id, a.id, `+titleOf+`, x.publish_at FROM scheduled_posts x
		  JOIN content_assets a ON a.workspace_id=x.workspace_id AND a.id=x.asset_id
		  WHERE x.workspace_id=$1 AND x.problem<>''
		ORDER BY 5 DESC LIMIT 100`, ws.String())
	return collect(rows, err, func(r pgx.Rows, v *Todo) error {
		var at time.Time
		if err := r.Scan(&v.Kind, &v.ID, &v.Asset, &v.Title, &at); err != nil {
			return err
		}
		switch v.Kind {
		case "approval":
			v.What, v.URL = "wants your approval", "/approvals/"+v.ID
		case "comment":
			v.What, v.URL = "has comments to read", "/comments"
		case "schedule":
			v.What, v.URL = "did not go out at its time", "/posts/"+v.ID
		case "conflict":
			v.What, v.URL = "has two versions to merge", "/conflicts/"+v.ID
		case "failed":
			v.What, v.URL = "failed to publish", "/posts/"+v.ID
		case "unknown":
			v.What, v.URL = "may or may not have published", "/activity"
		default:
			v.What, v.URL = "was changed where it is published", "/activity"
		}
		return nil
	})
}

func published(e Entry) bool {
	for _, st := range e.States {
		if st.Status == publishing.StatusPublished || st.Status == publishing.StatusOutOfSync {
			return true
		}
	}
	return false
}
