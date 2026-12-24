package newsletter

import (
	"context"
	"errors"
	"html"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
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

// Once sends one batch of confirmations and one of posts.
func (s *Sender) Once(ctx context.Context) error {
	return errors.Join(s.confirmations(ctx), s.posts(ctx))
}

func (s *Sender) link(path, token string) string {
	return strings.TrimRight(s.BlogBaseURL, "/") + path + "?token=" + url.QueryEscape(token)
}

func (s *Sender) confirmations(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `UPDATE newsletter_subscribers SET confirm_due=false, confirm_attempts=confirm_attempts+1, confirm_sent_at=now()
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
			if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_subscribers SET confirm_due=($2::int < $3::int) WHERE id=$1`, d.ID, d.Attempts, maxAttempts); err != nil {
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
		SELECT c.workspace_id, c.post_id, c.subscriber_id, c.attempts, r.email, r.token, r.status, p.slug, p.title,
			COALESCE(p.document->'metadata'->>'description',''), p.html, p.removed_at IS NOT NULL
		FROM claimed c
		JOIN newsletter_subscribers r ON r.id=c.subscriber_id
		JOIN owned_blog_posts p ON p.workspace_id=c.workspace_id AND p.id=c.post_id`, batch)
	if err != nil {
		return err
	}
	type due struct {
		Workspace, Post                                      string
		Subscriber                                           int64
		Attempts                                             int
		Email, Token, Status, Slug, Title, Description, HTML string
		Removed                                              bool
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	bodies := map[string]string{} // by post, with counted links
	for _, d := range list {
		state := "sent"
		if d.Removed || d.Status != "active" {
			state = "failed" // taken down or unsubscribed since it was queued
		} else {
			post := strings.TrimRight(s.BlogBaseURL, "/") + "/posts/" + url.PathEscape(d.Slug) + "?ref=newsletter"
			leave := s.link("/unsubscribe", d.Token)
			body := strings.ReplaceAll(ownedblog.Portable(d.HTML), `src="/media/`, `src="`+html.EscapeString(strings.TrimRight(s.BlogBaseURL, "/"))+`/media/`)
			if _, ok := bodies[d.Post]; !ok {
				if bodies[d.Post], err = s.counted(ctx, d.Workspace, d.Post, body); err != nil {
					// The email matters more than the figure.
					s.Log.WarnContext(ctx, "links not counted", "post", d.Post, "err", err.Error())
					bodies[d.Post] = body
				}
			}
			body = bodies[d.Post]
			err := s.Mail.Send(ctx, Message{To: d.Email, Subject: d.Title, Unsubscribe: leave,
				Text: d.Title + "\n\n" + d.Description + "\n\nRead it: " + post + "\n\nUnsubscribe: " + leave + "\n",
				HTML: `<div style="max-width:40rem;margin:0 auto;font:18px/1.6 Georgia,serif"><h1><a href="` + html.EscapeString(post) + `">` +
					html.EscapeString(d.Title) + `</a></h1>` + body + `<hr><p style="font-size:14px">You get this because you subscribed to ` +
					html.EscapeString(s.Title) + `. <a href="` + html.EscapeString(leave) + `">Unsubscribe</a></p></div>`})
			if err != nil {
				s.Log.WarnContext(ctx, "post not sent", "subscriber", d.Subscriber, "post", d.Post, "attempt", d.Attempts)
				state = "failed"
				if d.Attempts < maxAttempts {
					state = "queued"
				}
			}
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE newsletter_deliveries SET state=$4, next_at=now() + make_interval(mins => 5*attempts)
			WHERE workspace_id=$1 AND post_id=$2 AND subscriber_id=$3`, d.Workspace, d.Post, d.Subscriber, state); err != nil {
			return err
		}
	}
	return nil
}
