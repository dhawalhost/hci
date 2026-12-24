package newsletter

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"math/big"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// secret is a random address part that opens something. Only its hash is stored.
func secret() (token, hash string) {
	token = rand.Text() + rand.Text()[:10]
	return token, hashOf(token)
}

// signIns emails readers who asked to sign in a link and a code. Both are made
// here, so nothing but the email holds them.
func (s *Sender) signIns(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `UPDATE reader_sign_ins SET attempts=attempts+1, next_at=now()+interval '1 minute'
		WHERE id IN (SELECT id FROM reader_sign_ins WHERE sent_at IS NULL AND NOT viewer AND attempts < $2 AND next_at <= now() AND created_at > now()-interval '10 minutes'
			ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING id, email, ask_hash`, batch, maxAttempts)
	if err != nil {
		return err
	}
	type due struct {
		ID         int64
		Email, Ask string
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	for _, d := range list {
		n, err := rand.Int(rand.Reader, big.NewInt(1e8))
		if err != nil {
			return err
		}
		code := fmt.Sprintf("%08d", n)
		token, hash := secret()
		if _, err := s.Pool.Exec(ctx, `UPDATE reader_sign_ins SET link_hash=$2, code_hash=$3, sent_at=now() WHERE id=$1`, d.ID, hash, hashOf(d.Ask+":"+code)); err != nil {
			return err
		}
		link := s.link("/sign-in/link", token)
		err = s.Mail.Send(ctx, Message{To: d.Email, Subject: code + " is your code for " + oneLine(s.Title),
			Text: "Your code to sign in to " + s.Title + " is " + code + ".\n\nOr open this link:\n\n" + link +
				"\n\nBoth work for 20 minutes. If you did not ask for this, ignore this message: nobody can sign in without it.\n",
			HTML: `<p>Your code to sign in to ` + html.EscapeString(s.Title) + ` is <strong>` + code + `</strong>.</p><p>Or <a href="` + html.EscapeString(link) +
				`">sign in with this link</a>.</p><p>Both work for 20 minutes. If you did not ask for this, ignore this message: nobody can sign in without it.</p>`})
		if err != nil {
			s.Log.WarnContext(ctx, "sign-in email not sent", "request", d.ID)
			if _, err := s.Pool.Exec(ctx, `UPDATE reader_sign_ins SET sent_at=NULL WHERE id=$1`, d.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// replies tells readers that somebody answered their comment: another reader, or
// the author. A comment that waits for approval tells nobody yet.
func (s *Sender) replies(ctx context.Context) error {
	for _, q := range []struct{ claim, again string }{
		{`WITH due AS (UPDATE comments SET tell_due=false WHERE id IN (SELECT id FROM comments WHERE tell_due AND approved AND NOT gone ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
				RETURNING id, name, body, answers_id, post_id, workspace_id)
			SELECT d.id, d.name, d.body, r.email, r.token, p.title, p.slug FROM due d JOIN comments a ON a.id=d.answers_id JOIN newsletter_subscribers r ON r.id=a.subscriber_id AND r.tell_replies
			JOIN owned_blog_posts p ON p.workspace_id=d.workspace_id AND p.id=d.post_id AND p.removed_at IS NULL`,
			`UPDATE comments SET tell_due=true WHERE id=$1 AND created_at > now()-interval '1 hour'`},
		{`WITH due AS (UPDATE comments SET reply_tell_due=false WHERE id IN (SELECT id FROM comments WHERE reply_tell_due AND approved AND NOT gone ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED)
				RETURNING id, reply, subscriber_id, post_id, workspace_id)
			SELECT d.id, 'The author', d.reply, r.email, r.token, p.title, p.slug FROM due d JOIN newsletter_subscribers r ON r.id=d.subscriber_id AND r.tell_replies
			JOIN owned_blog_posts p ON p.workspace_id=d.workspace_id AND p.id=d.post_id AND p.removed_at IS NULL WHERE d.reply<>''`, ``},
	} {
		rows, err := s.Pool.Query(ctx, q.claim, batch)
		if err != nil {
			return err
		}
		type due struct {
			ID                                   int64
			Name, Body, Email, Token, Post, Slug string
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
		if err != nil {
			return err
		}
		for _, d := range list {
			page := s.site().at("/posts/"+url.PathEscape(d.Slug), "ref", "newsletter") + "#comments"
			stop := s.site().at("/unsubscribe", "token", d.Token, "letter", "replies")
			esc := html.EscapeString
			if err := s.Mail.Send(ctx, Message{To: d.Email, Subject: oneLine(d.Name + " answered your comment on " + d.Post), Unsubscribe: stop,
				Text: d.Name + " answered your comment on \"" + d.Post + "\":\n\n" + d.Body + "\n\nRead it on the blog: " + page + "\nStop these emails: " + stop + "\n",
				HTML: `<p>` + esc(d.Name) + ` answered your comment on “` + esc(d.Post) + `”:</p><blockquote>` + strings.ReplaceAll(esc(d.Body), "\n", "<br>") +
					`</blockquote><p><a href="` + esc(page) + `">Read it on the blog</a></p><p><a href="` + esc(stop) + `">Stop these emails</a></p>`}); err != nil {
				s.Log.WarnContext(ctx, "reply email not sent", "comment", d.ID)
				if q.again != "" {
					if _, err := s.Pool.Exec(ctx, q.again, d.ID); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}
