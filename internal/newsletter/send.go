package newsletter

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	batch       = 20
	maxAttempts = 3
)

// Sender sends what is due. A delivery is marked before it is sent, so a crash
// in between loses that one email rather than sending it twice.
type Sender struct {
	Pool        *pgxpool.Pool
	Mail        Mailer
	BlogBaseURL string
	Title       string
	Log         *slog.Logger
	Wake        <-chan struct{} // ends the sleep early
}

// Run sends until the context ends.
func (s *Sender) Run(ctx context.Context, every time.Duration) {
	for {
		if err := s.Once(ctx); err != nil && ctx.Err() == nil {
			s.Log.ErrorContext(ctx, "newsletter", "err", err.Error())
		}
		timer := time.NewTimer(every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.Wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// Once sends one batch of each kind of email that is due.
func (s *Sender) Once(ctx context.Context) error {
	return errors.Join(s.signIns(ctx), s.confirmations(ctx), s.tests(ctx), s.posts(ctx), s.automations(ctx), s.replies(ctx), s.alerts(ctx), s.staffAlerts(ctx))
}

func (s *Sender) site() Site {
	return Site{Base: strings.TrimRight(s.BlogBaseURL, "/"), Title: s.Title}
}

// letters finds newsletters by id for one round. 0 is the workspace's main one.
type letters struct {
	list  List
	known map[string][]Newsletter
}

func (s *Sender) newsletters() *letters {
	return &letters{List{Pool: s.Pool}, map[string][]Newsletter{}}
}

func (l *letters) get(ctx context.Context, ws string, id int64) (Newsletter, error) {
	all, ok := l.known[ws]
	if !ok {
		var err error
		if all, err = l.list.Newsletters(ctx, ws); err != nil {
			return Newsletter{}, err
		}
		l.known[ws] = all
	}
	for _, n := range all {
		if n.ID == id {
			return n, nil
		}
	}
	return all[0], nil
}

// tests sends the owner's test emails.
func (s *Sender) tests(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `UPDATE newsletter_tests SET attempts=attempts+1, next_at=now()+interval '2 minutes'
		WHERE id IN (SELECT id FROM newsletter_tests WHERE done_at IS NULL AND attempts < $2 AND next_at <= now() ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING id, message`, batch, maxAttempts)
	if err != nil {
		return err
	}
	type due struct {
		ID  int64
		Raw []byte
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	for _, d := range list {
		var m Message
		if err := json.Unmarshal(d.Raw, &m); err != nil {
			return err
		}
		if err := s.Mail.Send(ctx, m); err != nil {
			s.Log.WarnContext(ctx, "test email not sent", "test", d.ID)
			continue
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_tests SET done_at=now(), message='{}' WHERE id=$1`, d.ID); err != nil {
			return err
		}
	}
	if len(list) > 0 {
		_, err = s.Pool.Exec(ctx, `DELETE FROM newsletter_tests WHERE created_at < now() - interval '7 days'`)
	}
	return err
}

func (s *Sender) link(path, token string) string {
	return strings.TrimRight(s.BlogBaseURL, "/") + path + "?token=" + url.QueryEscape(token)
}

func (s *Sender) confirmations(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `UPDATE newsletter_subscribers SET confirm_due=false, confirm_failed=false, confirm_attempts=confirm_attempts+1, confirm_sent_at=now()
		WHERE id IN (SELECT id FROM newsletter_subscribers WHERE confirm_due AND status='pending' ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING id, email, token, confirm_attempts`, batch)
	if err != nil {
		return err
	}
	type due struct {
		ID           int64
		Email, Token string
		Attempts     int
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	for _, d := range list {
		link := s.link("/confirm", d.Token)
		err := s.Mail.Send(ctx, Message{To: d.Email, Subject: "Confirm your subscription to " + s.Title,
			Text: "Confirm that you want new posts from " + s.Title + " by email:\n\n" + link + "\n\nIf you did not ask for this, ignore this message.\n",
			HTML: `<p>Confirm that you want new posts from ` + html.EscapeString(s.Title) + ` by email:</p><p><a href="` + html.EscapeString(link) +
				`">Confirm my subscription</a></p><p>If you did not ask for this, ignore this message.</p>`})
		if err != nil {
			// Addresses stay out of the log.
			s.Log.WarnContext(ctx, "confirmation not sent", "subscriber", d.ID, "attempt", d.Attempts)
			if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_subscribers SET confirm_due=($2::int < $3::int), confirm_failed=($2::int >= $3::int AND NOT $4) WHERE id=$1`, d.ID, d.Attempts, maxAttempts, aboutReader(err)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Sender) posts(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `WITH claimed AS (
			UPDATE newsletter_deliveries d SET state='sending', attempts=attempts+1
			WHERE (d.workspace_id, d.post_id, d.subscriber_id) IN (
				SELECT workspace_id, post_id, subscriber_id FROM newsletter_deliveries
				WHERE state='queued' AND next_at <= now() ORDER BY next_at LIMIT $1 FOR UPDATE SKIP LOCKED)
			RETURNING d.workspace_id, d.post_id, d.subscriber_id, d.attempts)
		SELECT c.workspace_id, c.post_id, c.subscriber_id, c.attempts, r.email, r.name, r.token, r.status, COALESCE(p.slug,''),
			COALESCE(i.subject, p.title, ''), COALESCE(i.title, p.title, ''), COALESCE(i.description, p.document->'metadata'->>'description', ''),
			COALESCE(p.document->'metadata'->>'cover', v.document->'metadata'->>'cover', ''), COALESCE(i.html, p.html, ''),
			i.on_blog AND (p.id IS NULL OR p.removed_at IS NOT NULL), COALESCE(i.newsletter_id, 0), i.access, reader_keys(r.id)
		FROM claimed c
		JOIN newsletter_subscribers r ON r.id=c.subscriber_id
		JOIN newsletter_issues i ON i.workspace_id=c.workspace_id AND i.post_id=c.post_id
		LEFT JOIN owned_blog_posts p ON i.on_blog AND p.workspace_id=c.workspace_id AND p.id=c.post_id
		LEFT JOIN content_assets a ON NOT i.on_blog AND a.workspace_id=c.workspace_id AND a.id=i.asset_id
		LEFT JOIN content_revisions v ON v.workspace_id=a.workspace_id AND v.id=a.head_revision_id`, batch)
	if err != nil {
		return err
	}
	type due struct {
		Workspace, Post                                                            string
		Subscriber                                                                 int64
		Attempts                                                                   int
		Email, Name, Token, Status, Slug, Subject, Title, Description, Cover, HTML string
		Removed                                                                    bool
		Newsletter                                                                 int64
		Access, Keys                                                               []string
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	drafts, news := map[string]Draft{}, s.newsletters() // by post
	for _, d := range list {
		state, undelivered := "sent", false
		if d.Removed || d.Status != "active" {
			state = "failed" // taken down or unsubscribed since it was queued
		} else {
			draft, ok := drafts[d.Post]
			if !ok {
				n, err := news.get(ctx, d.Workspace, d.Newsletter)
				if err != nil {
					return err
				}
				l := Letter{Subject: d.Subject, Title: d.Title, Description: d.Description, Cover: d.Cover, HTML: d.HTML, Issue: d.Post, Access: d.Access}
				if d.Slug != "" {
					l.URL = s.site().at("/posts/"+url.PathEscape(d.Slug), "ref", "newsletter")
				}
				draft = s.compose(ctx, d.Workspace, d.Post, n, l)
				drafts[d.Post] = draft
			}
			if err := s.Mail.Send(ctx, draft.For(d.Email, d.Name, d.Token, d.Keys)); err != nil {
				s.Log.WarnContext(ctx, "post not sent", "subscriber", d.Subscriber, "post", d.Post, "attempt", d.Attempts)
				state, undelivered = "failed", !aboutReader(err)
				if d.Attempts < maxAttempts {
					state, undelivered = "queued", false
				}
			}
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_deliveries SET state=$4, undelivered=$5, next_at=now() + make_interval(mins => 5*attempts)
			WHERE workspace_id=$1 AND post_id=$2 AND subscriber_id=$3`, d.Workspace, d.Post, d.Subscriber, state, undelivered); err != nil {
			return err
		}
	}
	return nil
}

// compose designs a letter and sends its links through the blog's counter.
func (s *Sender) compose(ctx context.Context, ws, issue string, n Newsletter, l Letter) Draft {
	d := Compose(s.site(), n, l)
	body, err := s.counted(ctx, ws, issue, d.body)
	more := ""
	if err == nil {
		more, err = s.counted(ctx, ws, issue, d.more)
	}
	if err != nil {
		// The email matters more than the figure.
		s.Log.WarnContext(ctx, "links not counted", "post", issue, "err", err.Error())
		return d
	}
	d.body, d.more = body, more
	return d
}
