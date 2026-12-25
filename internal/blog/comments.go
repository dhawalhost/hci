package blog

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// CommentsSetting is the site_keys name that opens comments: "on" for anyone, or
// an access key for only those readers. TrustSetting, when "on", shows members'
// comments without waiting for the owner.
const (
	CommentsSetting = "comments"
	TrustSetting    = "comments_trust"
)

const (
	maxName    = 60
	maxComment = 2000
)

// Comment is one comment, with the author's reply if there is one.
type Comment struct {
	ID, Parent                          int64 // Parent 0: not a reply
	Name, Body, Reply                   string
	At                                  time.Time
	Likes                               int
	Pinned, Gone, Edited, Waiting, Mine bool
	Liked, Member                       bool
	Replies                             []Comment `db:"-"`
}

// commentStore keeps comments. A store without it has none.
type commentStore interface {
	// Comments reports what this session may see, oldest first, and who may
	// comment (see CommentsSetting); empty: comments are closed.
	Comments(ctx context.Context, post, session string) ([]Comment, string, error)
	// Say answers "shown", "waiting", "no" or "full".
	Say(ctx context.Context, post, session string, above int64, name, body string) (string, error)
	// Act does "like", "unlike", "report", "edit" or "delete", and answers "ok", "waiting" or "no".
	Act(ctx context.Context, session string, comment int64, act, body string) (string, error)
}

// talk is the comment section under a post. Nil: comments are closed.
type talk struct {
	List                []Comment
	Count               int
	Name, Body, Problem string
	Above               int64  // the comment whose reply is being handed back
	Said                string // what just happened
	Can, SignIn         bool   // may comment; could after signing in
	Act                 bool   // signed in, so may like and report
	Known               string // the name they comment under
	Waits               bool   // the owner reads it first
	Sort                string
	Sorts               []string
}

// commentView is a comment with the page it is drawn on.
type commentView struct {
	Comment
	Page page
}

// Comments implements commentStore through the functions the public role may call.
func (s PostgresStore) Comments(ctx context.Context, post, session string) ([]Comment, string, error) {
	v, _, err := s.SiteKey(ctx, CommentsSetting)
	if err != nil || v == "" || v == "off" {
		return nil, "", err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, parent, name, body, reply, created_at, likes, pinned, gone, edited, waiting, mine, liked, member FROM blog_thread($1,$2,$3)`,
		s.WorkspaceID, post, session)
	if err != nil {
		return nil, "", err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Comment])
	return out, v, err
}

func (s PostgresStore) Say(ctx context.Context, post, session string, above int64, name, body string) (said string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT blog_say($1,$2,$3,$4,$5,$6)`, s.WorkspaceID, post, session, above, name, body).Scan(&said)
	return said, err
}

func (s PostgresStore) Act(ctx context.Context, session string, comment int64, act, body string) (said string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT blog_comment_act($1,$2,$3,$4,$5)`, s.WorkspaceID, session, comment, act, body).Scan(&said)
	return said, err
}

// threads hangs replies under what they answer and sorts the rest.
func threads(all []Comment, sort string) (top []Comment, count int) {
	under := map[int64][]Comment{}
	for _, c := range all {
		if !c.Gone {
			count++
		}
		if c.Parent != 0 {
			under[c.Parent] = append(under[c.Parent], c)
		}
	}
	for _, c := range all {
		if c.Parent == 0 {
			c.Replies = under[c.ID]
			top = append(top, c)
		}
	}
	slices.SortStableFunc(top, func(a, b Comment) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		switch {
		case sort == "best" && a.Likes != b.Likes:
			return b.Likes - a.Likes
		case sort == "newest":
			return b.At.Compare(a.At)
		}
		return 0
	})
	return top, count
}

var said = map[string]string{
	"waiting":  "Thank you. Your comment appears once the author has read it.",
	"shown":    "Your comment is up.",
	"reported": "Thank you. The author will look at that comment.",
	"deleted":  "Your comment is deleted.",
	"edited":   "Your comment is changed.",
}

// section is the comments under a post for this reader; nil: none. draft hands
// a comment back to its writer.
func (s *server) section(r *http.Request, p Post, draft *talk) *talk {
	store, ok := s.store.(commentStore)
	if !ok {
		return nil
	}
	list, who, err := store.Comments(r.Context(), p.ID, s.session(r))
	if err != nil {
		// The post still reads without its comments.
		s.log.WarnContext(r.Context(), "comments unavailable", "err", err)
		return nil
	}
	if who == "" {
		return nil
	}
	t := draft
	if t == nil {
		t = &talk{Said: said[r.URL.Query().Get("said")]}
	}
	reader := readerOf(r)
	if t.Sort = r.URL.Query().Get("sort"); t.Sort != "best" && t.Sort != "newest" {
		t.Sort = "oldest"
	}
	t.List, t.Count = threads(list, t.Sort)
	if len(t.List) > 1 {
		t.Sorts = []string{"oldest", "newest", "best"}
	}
	t.Can = who == "on" || reader != nil && inAudience(who, reader)
	t.Waits = true
	if reader != nil {
		t.Known, t.Act = cut(reader.Name, maxName), t.Can && !reader.Viewer
		if t.Can = t.Can && !reader.Viewer; t.Can {
			if k, ok := s.store.(keyStore); ok {
				v, _, _ := k.SiteKey(r.Context(), TrustSetting)
				t.Waits = v != "on"
			}
		}
	} else if _, on := s.accounts(r.Context()); on {
		t.SignIn = true
	}
	return t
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

// commentForm reads a form sent to a post's comments, or answers.
func (s *server) commentForm(w http.ResponseWriter, r *http.Request) (store commentStore, p Post, words string, ok bool) {
	store, has := s.store.(commentStore)
	if !has {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	// Another site must not be able to post through a visitor's browser.
	if s.foreign(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "That is too long for a comment.", http.StatusRequestEntityTooLarge)
		return
	}
	p, err := s.store.Get(r.Context(), r.PathValue("slug"))
	if err != nil {
		s.gone(w, r, err)
		return
	}
	if p.Page {
		s.missing(w, r, http.StatusNotFound) // pages have no comments
		return
	}
	return store, p, clean(strings.ReplaceAll(r.PostForm.Get("comment"), "\r\n", "\n")), true
}

const badLength = "Write a comment of up to 2,000 characters."

func goodLength(body string) bool {
	n := utf8.RuneCountInString(body)
	return n >= 2 && n <= maxComment
}

func commented(p Post, what string) string {
	return "/posts/" + url.PathEscape(p.Slug) + "?said=" + what + "#comments"
}

func (s *server) comment(w http.ResponseWriter, r *http.Request) {
	store, p, words, ok := s.commentForm(w, r)
	if !ok {
		return
	}
	if r.PostForm.Get("website") != "" { // a field people cannot see: only bots fill it
		http.Redirect(w, r, commented(p, "waiting"), http.StatusSeeOther)
		return
	}
	t := &talk{Name: clean(strings.ReplaceAll(r.PostForm.Get("name"), "\n", " ")), Body: words}
	t.Above, _ = strconv.ParseInt(r.PostForm.Get("above"), 10, 64)
	name := t.Name
	if who := readerOf(r); who != nil && who.Name != "" {
		name = cut(who.Name, maxName)
	}
	status := http.StatusBadRequest
	switch {
	case name == "" || utf8.RuneCountInString(name) > maxName:
		t.Problem = "Give a name of up to 60 characters."
	case !goodLength(t.Body):
		t.Problem = badLength
	case !s.commentLimit.allow(client(r)):
		status, t.Problem = http.StatusTooManyRequests, "That is a lot of comments. Try again in an hour."
	default:
		sess := ""
		if readerOf(r) != nil {
			sess = s.session(r)
		}
		said, err := store.Say(r.Context(), p.ID, sess, t.Above, name, t.Body)
		if err != nil {
			s.gone(w, r, err)
			return
		}
		switch said {
		case "shown", "waiting":
			if said == "waiting" && s.site.OnSubscribe != nil {
				s.site.OnSubscribe() // the owner may want an email about it
			}
			http.Redirect(w, r, commented(p, said), http.StatusSeeOther)
			return
		case "no":
			status, t.Problem = http.StatusForbidden, "You cannot comment here."
		default:
			status, t.Problem = http.StatusServiceUnavailable, "Comments cannot be taken just now. Your words are still here."
		}
	}
	// Hand the words back, so nothing has to be written twice.
	s.showPost(w, r, status, p.Slug, t)
}

// commentAct is what a signed-in reader does with a comment.
func (s *server) commentAct(w http.ResponseWriter, r *http.Request) {
	store, p, words, ok := s.commentForm(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	act := r.PostForm.Get("do")
	if err != nil || !slices.Contains([]string{"like", "unlike", "report", "edit", "delete"}, act) {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	if readerOf(r) == nil {
		http.Redirect(w, r, "/sign-in?"+url.Values{"back": {p.Path() + "#comments"}}.Encode(), http.StatusSeeOther)
		return
	}
	if act == "edit" && !goodLength(words) {
		s.showPost(w, r, http.StatusBadRequest, p.Slug, &talk{Problem: badLength})
		return
	}
	did, err := store.Act(r.Context(), s.session(r), id, act, words)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		s.fail(w, r, err)
		return
	}
	if did == "no" {
		s.showPost(w, r, http.StatusForbidden, p.Slug, &talk{Problem: "That could not be done."})
		return
	}
	at := "/posts/" + url.PathEscape(p.Slug) + "#comment-" + strconv.FormatInt(id, 10)
	switch {
	case did == "waiting":
		at = commented(p, "waiting")
	case act == "report":
		at = commented(p, "reported")
	case act == "delete":
		s.stir()
		at = commented(p, "deleted")
	case act == "edit":
		at = commented(p, "edited")
	}
	http.Redirect(w, r, at, http.StatusSeeOther)
}
