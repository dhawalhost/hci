package admin

import (
	"context"
	"net/http"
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
}

// Comments lists them: those waiting first, then the newest.
func (q Queries) Comments(ctx context.Context, ws identity.ID) ([]Comment, error) {
	rows, err := q.Pool.Query(ctx, `SELECT c.id, p.title, p.slug, c.name, c.body, c.reply, c.approved, c.created_at
		FROM comments c JOIN owned_blog_posts p ON p.workspace_id=c.workspace_id AND p.id=c.post_id
		WHERE c.workspace_id=$1 ORDER BY c.approved, c.created_at DESC, c.id DESC LIMIT 600`, ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Comment])
}

// CommentsOpen reports whether readers may comment.
func (q Queries) CommentsOpen(ctx context.Context, ws identity.ID) (bool, error) {
	var open bool
	err := q.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM site_keys WHERE workspace_id=$1 AND name=$2 AND value='on')`,
		ws.String(), blog.CommentsSetting).Scan(&open)
	return open, err
}

// OpenComments lets readers comment, or stops them.
func (q Queries) OpenComments(ctx context.Context, ws identity.ID, open bool) error {
	v := "off"
	if open {
		v = "on"
	}
	_, err := q.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws.String(), blog.CommentsSetting, v)
	return err
}

// AnswerComment shows a comment with the owner's reply, which may be empty.
func (q Queries) AnswerComment(ctx context.Context, ws identity.ID, id int64, reply string) error {
	_, err := q.Pool.Exec(ctx, `UPDATE comments SET approved=true, reply=$3 WHERE workspace_id=$1 AND id=$2`, ws.String(), id, reply)
	return err
}

// DeleteComment removes it for good.
func (q Queries) DeleteComment(ctx context.Context, ws identity.ID, id int64) error {
	_, err := q.Pool.Exec(ctx, `DELETE FROM comments WHERE workspace_id=$1 AND id=$2`, ws.String(), id)
	return err
}

type commentsPage struct {
	Open    bool
	Waiting []Comment
	Shown   []Comment
}

func (s *server) comments(w http.ResponseWriter, r *http.Request, sess session) {
	all, err := s.svc.Data.Comments(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	c := &commentsPage{}
	if c.Open, err = s.svc.Data.CommentsOpen(r.Context(), s.ws); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, one := range all {
		if one.Approved {
			c.Shown = append(c.Shown, one)
		} else {
			c.Waiting = append(c.Waiting, one)
		}
	}
	s.render(w, http.StatusOK, "comments", page{Title: "Comments", Email: sess.Email, CSRF: sess.CSRF, Section: "comments", Comments: c})
}

func (s *server) openComments(w http.ResponseWriter, r *http.Request, sess session) {
	if err := s.svc.Data.OpenComments(r.Context(), s.ws, r.PostForm.Get("open") == "1"); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/comments", http.StatusSeeOther)
}

func (s *server) decideComment(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	reply := strings.TrimSpace(strings.ReplaceAll(r.PostForm.Get("reply"), "\r\n", "\n"))
	switch {
	case err != nil:
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such comment.", "")
		return
	case r.PostForm.Get("do") == "delete":
		err = s.svc.Data.DeleteComment(r.Context(), s.ws, id)
	case utf8.RuneCountInString(reply) > 2000:
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Reply too long", "Keep a reply to 2,000 characters.", reply)
		return
	default:
		err = s.svc.Data.AnswerComment(r.Context(), s.ws, id, reply)
	}
	if err != nil {
		s.fail(w, r, sess, err, reply)
		return
	}
	http.Redirect(w, r, "/comments", http.StatusSeeOther)
}
