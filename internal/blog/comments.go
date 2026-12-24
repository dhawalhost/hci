package blog

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// CommentsSetting is the site_keys name that opens comments, when "on".
const CommentsSetting = "comments"

const (
	maxName    = 60
	maxComment = 2000
)

// Comment is one approved comment, with the author's reply if there is one.
type Comment struct {
	Name, Body, Reply string
	At                time.Time
}

// commentStore keeps comments. A store without it has none.
type commentStore interface {
	// Comments reports the approved comments, and whether readers may add one.
	Comments(ctx context.Context, slug string) ([]Comment, bool, error)
	// AddComment reports false when it was not taken.
	AddComment(ctx context.Context, slug, name, body string) (bool, error)
}

// talk is the comment section under a post. Nil: comments are closed.
type talk struct {
	List                []Comment
	Name, Body, Problem string
	Sent                bool
}

// postID finds the live post at slug.
func (s PostgresStore) postID(ctx context.Context, slug string) (id string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT id FROM owned_blog_posts
		WHERE workspace_id=$1 AND ($2='' OR destination_id=$2) AND slug=$3 AND removed_at IS NULL LIMIT 1`,
		s.WorkspaceID, s.DestinationID, slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// Comments implements commentStore through the function the public role may call.
func (s PostgresStore) Comments(ctx context.Context, slug string) ([]Comment, bool, error) {
	v, _, err := s.SiteKey(ctx, CommentsSetting)
	if err != nil || v != "on" {
		return nil, false, err
	}
	id, err := s.postID(ctx, slug)
	if err != nil {
		return nil, false, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT name, body, reply, created_at FROM blog_comments($1,$2)`, s.WorkspaceID, id)
	if err != nil {
		return nil, false, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Comment])
	return out, true, err
}

// AddComment queues a comment for the owner to approve.
func (s PostgresStore) AddComment(ctx context.Context, slug, name, body string) (ok bool, err error) {
	id, err := s.postID(ctx, slug)
	if err != nil {
		return false, err
	}
	err = s.Pool.QueryRow(ctx, `SELECT blog_comment($1,$2,$3,$4)`, s.WorkspaceID, id, name, body).Scan(&ok)
	return ok, err
}

// clean drops control characters, which no one types on purpose.
func clean(in string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(in, "")))
}

func (s *server) comment(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(commentStore)
	slug := r.PathValue("slug")
	if !ok {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	// Another site must not be able to post through a visitor's browser.
	if o := r.Header.Get("Origin"); r.Header.Get("Sec-Fetch-Site") == "cross-site" || o != "" && o != "null" && o != s.site.BaseURL {
		http.Error(w, "Comments are sent from the post's own page.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "That is too long for a comment.", http.StatusRequestEntityTooLarge)
		return
	}
	back := "/posts/" + url.PathEscape(slug) + "?commented=1#comments"
	if r.PostForm.Get("website") != "" { // a field people cannot see: only bots fill it
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if p, err := s.store.Get(r.Context(), slug); err == nil && p.Page {
		s.missing(w, r, http.StatusNotFound) // pages have no comments
		return
	}
	t := &talk{Name: clean(strings.ReplaceAll(r.PostForm.Get("name"), "\n", " ")),
		Body: clean(strings.ReplaceAll(r.PostForm.Get("comment"), "\r\n", "\n"))}
	status := http.StatusBadRequest
	switch n := utf8.RuneCountInString(t.Body); {
	case t.Name == "" || utf8.RuneCountInString(t.Name) > maxName:
		t.Problem = "Give a name of up to 60 characters."
	case n < 2 || n > maxComment:
		t.Problem = "Write a comment of up to 2,000 characters."
	case !s.commentLimit.allow(client(r)):
		status, t.Problem = http.StatusTooManyRequests, "That is a lot of comments. Try again in an hour."
	default:
		taken, err := store.AddComment(r.Context(), slug, t.Name, t.Body)
		if err != nil {
			s.gone(w, r, err)
			return
		}
		if taken {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		status, t.Problem = http.StatusServiceUnavailable, "Comments cannot be taken just now. Your words are still here."
	}
	// Hand the words back, so nothing has to be written twice.
	s.showPost(w, r, status, slug, t)
}
