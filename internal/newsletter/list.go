package newsletter

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// List is the owner's view of one workspace's subscribers and issues.
type List struct{ Pool *pgxpool.Pool }

type Subscriber struct {
	ID            int64
	Email, Status string
	Created       time.Time
}

// Issue says how emailing one post went.
type Issue struct {
	Post                  string // the blog post's id
	Sent, Waiting, Failed int
	Created               time.Time
}

var (
	ErrNoSubscribers = errors.New("newsletter: nobody has confirmed a subscription yet")
	ErrAlreadySent   = errors.New("newsletter: this post was already emailed")
	ErrNotPublished  = errors.New("newsletter: the post is not on the blog")
)

// Subscribers lists the newest first.
func (l List) Subscribers(ctx context.Context, ws string) ([]Subscriber, error) {
	rows, err := l.Pool.Query(ctx, `SELECT id, email, status, created_at FROM newsletter_subscribers
		WHERE workspace_id=$1 ORDER BY id DESC LIMIT 500`, ws)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Subscriber])
}

func (l List) Active(ctx context.Context, ws string) (n int, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT count(*) FROM newsletter_subscribers WHERE workspace_id=$1 AND status='active'`, ws).Scan(&n)
	return n, err
}

// Remove deletes a subscriber and their address for good.
func (l List) Remove(ctx context.Context, ws string, id int64) error {
	_, err := l.Pool.Exec(ctx, `DELETE FROM newsletter_subscribers WHERE workspace_id=$1 AND id=$2`, ws, id)
	return err
}

// Issue reports on a published post, or found=false if it was never emailed.
func (l List) Issue(ctx context.Context, ws, post string) (i Issue, found bool, err error) {
	err = l.Pool.QueryRow(ctx, `SELECT i.post_id, i.created_at,
			count(*) FILTER (WHERE d.state='sent'), count(*) FILTER (WHERE d.state IN ('queued','sending')), count(*) FILTER (WHERE d.state='failed')
		FROM newsletter_issues i LEFT JOIN newsletter_deliveries d ON d.workspace_id=i.workspace_id AND d.post_id=i.post_id
		WHERE i.workspace_id=$1 AND i.post_id=$2 GROUP BY i.post_id, i.created_at`, ws, post).
		Scan(&i.Post, &i.Created, &i.Sent, &i.Waiting, &i.Failed)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

// Queue emails a published post to everyone subscribed now. A post goes out once.
func (l List) Queue(ctx context.Context, ws, post, by string) (int, error) {
	tx, err := l.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `INSERT INTO newsletter_issues (workspace_id, post_id, created_by)
		SELECT workspace_id, id, $3 FROM owned_blog_posts WHERE workspace_id=$1 AND id=$2 AND removed_at IS NULL
		ON CONFLICT DO NOTHING`, ws, post, by)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		var sent bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM newsletter_issues WHERE workspace_id=$1 AND post_id=$2)`, ws, post).Scan(&sent); err != nil {
			return 0, err
		}
		if sent {
			return 0, ErrAlreadySent
		}
		return 0, ErrNotPublished
	}
	tag, err = tx.Exec(ctx, `INSERT INTO newsletter_deliveries (workspace_id, post_id, subscriber_id)
		SELECT workspace_id, $2, id FROM newsletter_subscribers WHERE workspace_id=$1 AND status='active'`, ws, post)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrNoSubscribers
	}
	return int(tag.RowsAffected()), tx.Commit(ctx)
}
