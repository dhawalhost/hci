package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
)

// Comment is one reader's comment, as the owner sees it.
type Comment struct {
	ID                             int64
	Title, Slug, Name, Body, Reply string
	Approved                       bool
	At                             time.Time
	To, ToBody                     string // whom it answers, and what they wrote
	Person                         int64  // the subscriber who wrote it; 0: not signed in
	Likes, Reports                 int
	Pinned, Edited, Top            bool
}

// Comments lists them: those waiting first, then the newest.
func (q Queries) Comments(ctx context.Context, ws identity.ID) ([]Comment, error) {
	rows, err := q.Pool.Query(ctx, `SELECT c.id, p.title, p.slug, c.name, c.body, c.reply, c.approved, c.created_at,
			COALESCE(a.name, ''), COALESCE(a.body, ''), COALESCE(c.subscriber_id, 0),
			(SELECT count(*) FROM comment_likes l WHERE l.comment_id=c.id), (SELECT count(*) FROM comment_reports l WHERE l.comment_id=c.id),
			c.pinned, c.edited_at IS NOT NULL, c.parent_id IS NULL
		FROM comments c JOIN owned_blog_posts p ON p.workspace_id=c.workspace_id AND p.id=c.post_id LEFT JOIN comments a ON a.id=c.answers_id
		WHERE c.workspace_id=$1 AND NOT c.gone ORDER BY c.approved, c.created_at DESC, c.id DESC LIMIT 600`, ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Comment])
}

// AnswerComment shows a comment with the owner's reply, which may be empty. A
// member hears of a new reply by email.
func (q Queries) AnswerComment(ctx context.Context, ws identity.ID, id int64, reply string) error {
	_, err := q.Pool.Exec(ctx, `UPDATE comments SET approved=true, reply=$3,
		reply_tell_due=$3<>'' AND (reply_tell_due OR $3<>reply AND subscriber_id IS NOT NULL) WHERE workspace_id=$1 AND id=$2 AND NOT gone`, ws.String(), id, reply)
	return err
}

// PinComment puts a comment above the others, or back.
func (q Queries) PinComment(ctx context.Context, ws identity.ID, id int64, on bool) error {
	_, err := q.Pool.Exec(ctx, `UPDATE comments SET pinned=$3 WHERE workspace_id=$1 AND id=$2 AND parent_id IS NULL AND NOT gone`, ws.String(), id, on)
	return err
}

// KeepComment forgets the reports about a comment.
func (q Queries) KeepComment(ctx context.Context, ws identity.ID, id int64) error {
	_, err := q.Pool.Exec(ctx, `DELETE FROM comment_reports r USING comments c WHERE c.id=r.comment_id AND c.workspace_id=$1 AND c.id=$2`, ws.String(), id)
	return err
}

// DeleteComment removes it for good. If others answered it, their words stay.
func (q Queries) DeleteComment(ctx context.Context, ws identity.ID, id int64) error {
	_, err := q.Pool.Exec(ctx, `SELECT comment_take_back(id) FROM comments WHERE workspace_id=$1 AND id=$2`, ws.String(), id)
	return err
}

type commentsPage struct {
	Open, Trust, Accounts    bool
	Who                      []audience
	Of                       string // only this member's comments are listed
	Waiting, Reported, Shown []Comment
}

func (s *server) comments(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	all, err1 := s.svc.Data.Comments(ctx, s.ws)
	who, err2 := s.svc.Data.Setting(ctx, s.ws, blog.CommentsSetting)
	trust, err3 := s.svc.Data.Setting(ctx, s.ws, blog.TrustSetting)
	on, err4 := s.accountsOn(ctx)
	c := &commentsPage{Open: who != "" && who != "off", Trust: trust == "on", Accounts: on}
	chosen := who
	if !c.Open {
		chosen = "on"
	}
	var err5 error
	c.Who, err5 = s.audiences(ctx, []audience{{Key: "on", Name: "Anyone"}}, chosen)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	of, _ := strconv.ParseInt(r.URL.Query().Get("of"), 10, 64)
	for _, one := range all {
		if of != 0 {
			if one.Person != of {
				continue
			}
			c.Of = one.Name
		}
		switch {
		case !one.Approved:
			c.Waiting = append(c.Waiting, one)
		case one.Reports > 0:
			c.Reported = append(c.Reported, one)
		default:
			c.Shown = append(c.Shown, one)
		}
	}
	s.render(w, http.StatusOK, "comments", page{Title: "Comments", Email: sess.Email, CSRF: sess.CSRF, Section: "comments", Comments: c,
		Message: told(r, map[string]string{"saved": "Saved."})})
}

// openComments opens or closes comments, and says who may write them.
func (s *server) openComments(w http.ResponseWriter, r *http.Request, sess session) {
	ctx, who := r.Context(), "off"
	if r.PostForm.Get("open") == "1" {
		who = "on"
		if v := r.PostForm.Get("who"); v != "" {
			all, err := s.audiences(ctx, []audience{{Key: "on"}})
			if err != nil {
				s.fail(w, r, sess, err, "")
				return
			}
			if !slices.ContainsFunc(all, func(a audience) bool { return a.Key == v }) {
				s.message(w, r, http.StatusUnprocessableEntity, sess, "Not saved", "Choose who can comment from the list.", "")
				return
			}
			who = v
		}
	}
	err := s.svc.Data.Set(ctx, s.ws, blog.CommentsSetting, who)
	if err == nil && r.PostForm.Get("rules") == "1" {
		trust := "off"
		if r.PostForm.Get("trust") != "" {
			trust = "on"
		}
		err = s.svc.Data.Set(ctx, s.ws, blog.TrustSetting, trust)
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/comments", http.StatusSeeOther)
}

func (s *server) decideComment(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	reply := strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get("reply"), "\r\n", "\n"))
	if err != nil {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such comment.", "")
		return
	}
	switch do := r.PostForm.Get("do"); do {
	case "delete":
		err = s.svc.Data.DeleteComment(r.Context(), s.ws, id)
	case "pin", "unpin":
		err = s.svc.Data.PinComment(r.Context(), s.ws, id, do == "pin")
	case "keep":
		err = s.svc.Data.KeepComment(r.Context(), s.ws, id)
	default:
		if utf8.RuneCountInString(reply) > 2000 {
			s.message(w, r, http.StatusUnprocessableEntity, sess, "Reply too long", "Keep a reply to 2,000 characters.", reply)
			return
		}
		err = s.svc.Data.AnswerComment(r.Context(), s.ws, id, reply)
		s.wake() // somebody may be told by email
	}
	if err != nil {
		s.fail(w, r, sess, err, reply)
		return
	}
	http.Redirect(w, r, "/comments", http.StatusSeeOther)
}
