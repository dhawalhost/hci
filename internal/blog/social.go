package blog

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/social"
)

// The blog's side of the social web: who it is, what it wrote, and a box for
// messages. It keeps them unread; the worker checks who sent them and answers.

const maxMessage = 256 << 10

// Note is something the blog said on the social web, outside its posts.
type Note struct {
	Object string // as other servers read it
	HTML   string
	At     time.Time
}

type socialStore interface {
	// Receive answers "kept", "ignored" or "full".
	Receive(ctx context.Context, kind, actor string, heads map[string]string, body []byte) (string, error)
	SocialCounts(ctx context.Context) (followers, following, notes int64, err error)
	Reactions(ctx context.Context, post string) (likes, boosts int64, err error)
	// Notes lists the newest public ones, or the one with this address.
	Notes(ctx context.Context, uri string) ([]Note, error)
	ByID(ctx context.Context, id string) (Post, error)
}

func (s PostgresStore) Receive(ctx context.Context, kind, actor string, heads map[string]string, body []byte) (did string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT blog_social_receive($1,$2,$3,$4,$5)`, s.WorkspaceID, kind, actor, heads, body).Scan(&did)
	return did, err
}

func (s PostgresStore) SocialCounts(ctx context.Context) (followers, following, notes int64, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT followers, following, notes FROM blog_social_counts($1)`, s.WorkspaceID).Scan(&followers, &following, &notes)
	return followers, following, notes, err
}

func (s PostgresStore) Reactions(ctx context.Context, post string) (likes, boosts int64, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT likes, boosts FROM blog_social_post($1,$2)`, s.WorkspaceID, post).Scan(&likes, &boosts)
	return likes, boosts, err
}

func (s PostgresStore) Notes(ctx context.Context, uri string) ([]Note, error) {
	rows, err := s.Pool.Query(ctx, `SELECT object, html, at FROM blog_social_notes($1,$2)`, s.WorkspaceID, uri)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Note])
}

// ByID reads a live post by its id, which never changes.
func (s PostgresStore) ByID(ctx context.Context, id string) (Post, error) {
	var body string
	var removed bool
	p, err := scanPost(s.Pool.QueryRow(ctx, `SELECT `+metaCols+`, html, removed_at IS NOT NULL FROM owned_blog_posts
		WHERE workspace_id=$1 AND ($2='' OR destination_id=$2) AND id=$3`, s.WorkspaceID, s.DestinationID, id), &body, &removed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Post{}, ErrNotFound
	case err != nil:
		return Post{}, err
	case removed:
		return Post{}, ErrRemoved
	}
	p.HTML = body
	return p, nil
}

// SocialArticle is a live post as followers on other servers get it.
func (s PostgresStore) SocialArticle(ctx context.Context, base, id string) (social.Article, bool, error) {
	p, err := s.ByID(ctx, id)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRemoved) {
		return social.Article{}, false, nil
	}
	return socialArticle(p, base), err == nil, err
}

func socialArticle(p Post, base string) social.Article {
	whole := func(at string) string {
		if strings.HasPrefix(at, "/") {
			return base + at
		}
		return at
	}
	a := social.Article{ID: p.ID, Title: p.Title, Summary: p.Description, URL: base + p.Path(), Cover: whole(p.Cover), Topics: labels(p.Tags),
		Published: p.Published, Updated: p.Updated, HTML: ownedblog.Whole(ownedblog.Portable(p.HTML), base)}
	if len(p.Access) > 0 {
		a.HTML += "<p>" + content.RestNote(p.Access) + "</p>\n"
	}
	return a
}

// account is the blog on the social web, if it is there now.
func (s *server) account(ctx context.Context) (social.Account, socialStore, bool) {
	store, ok := s.store.(socialStore)
	if !ok {
		return social.Account{}, nil, false
	}
	a := published[social.Account](ctx, s, social.Setting)
	return a, store, a.On && a.Handle != ""
}

func (s *server) socialRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/webfinger", s.onSocial(s.webFinger))
	mux.HandleFunc("GET /ap/actor", s.onSocial(s.actor))
	mux.HandleFunc("GET /ap/outbox", s.onSocial(s.outbox))
	mux.HandleFunc("GET /ap/followers", s.onSocial(s.socialList))
	mux.HandleFunc("GET /ap/following", s.onSocial(s.socialList))
	mux.HandleFunc("GET /ap/posts/{id}", s.onSocial(s.socialPost))
	mux.HandleFunc("GET /ap/notes/{id}", s.onSocial(s.socialNote))
	mux.HandleFunc("GET /notes/{id}", s.onSocial(s.notePage))
	mux.HandleFunc("POST /ap/inbox", s.onSocial(s.inbox))
	mux.HandleFunc("GET /recommendations", s.recommendations)
}

type socialHandler func(http.ResponseWriter, *http.Request, social.Account, socialStore)

func (s *server) onSocial(next socialHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, store, on := s.account(r.Context())
		if !on {
			s.missing(w, r, http.StatusNotFound)
			return
		}
		next(w, r, a, store)
	}
}

func (s *server) document(w http.ResponseWriter, r *http.Request, kind string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write(b)
}

func (s *server) webFinger(w http.ResponseWriter, r *http.Request, a social.Account, _ socialStore) {
	asked := r.URL.Query().Get("resource")
	base := s.site.BaseURL
	switch strings.ToLower(asked) {
	case "acct:" + a.Handle + "@" + social.Host(base), strings.ToLower(social.Actor(base)), strings.ToLower(base) + "/", strings.ToLower(base):
	default:
		http.Error(w, "no such account", http.StatusNotFound)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	s.document(w, r, "application/jrd+json", social.WebFinger(base, a))
}

func (s *server) actor(w http.ResponseWriter, r *http.Request, a social.Account, _ socialStore) {
	v := s.settings(r.Context())
	s.document(w, r, social.MediaType, social.Profile(s.site.BaseURL, a, s.site.Title, s.absolute(v.Icon), s.absolute(v.SocialImage)))
}

// outbox holds the newest posts and notes, for servers that look before they follow.
func (s *server) outbox(w http.ResponseWriter, r *http.Request, _ social.Account, store socialStore) {
	posts, err1 := s.store.List(r.Context(), listLimit)
	notes, err2 := store.Notes(r.Context(), "")
	_, _, said, err3 := store.SocialCounts(r.Context())
	if err := errors.Join(err1, err2, err3); err != nil {
		s.fail(w, r, err)
		return
	}
	base, items := s.site.BaseURL, []any{}
	total := int64(len(posts)) + said
	for len(items) < feedLimit && (len(posts) > 0 || len(notes) > 0) {
		if len(notes) == 0 || len(posts) > 0 && posts[0].Published.After(notes[0].At) {
			items = append(items, social.Wrap(base, "Create", socialArticle(posts[0], base).Object(base)))
			posts = posts[1:]
			continue
		}
		var o map[string]any
		if json.Unmarshal([]byte(notes[0].Object), &o) == nil {
			items = append(items, social.Wrap(base, "Create", o))
		}
		notes = notes[1:]
	}
	s.document(w, r, social.MediaType, social.Collection(base+"/ap/outbox", total, items))
}

// socialList says how many follow, or are followed. Who they are stays here.
func (s *server) socialList(w http.ResponseWriter, r *http.Request, _ social.Account, store socialStore) {
	followers, following, _, err := store.SocialCounts(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	n := followers
	if strings.HasSuffix(r.URL.Path, "/following") {
		n = following
	}
	s.document(w, r, social.MediaType, social.Collection(s.site.BaseURL+r.URL.Path, n, nil))
}

func (s *server) socialPost(w http.ResponseWriter, r *http.Request, _ social.Account, store socialStore) {
	p, err := store.ByID(r.Context(), r.PathValue("id"))
	if err != nil || p.Page {
		if err == nil {
			err = ErrNotFound
		}
		s.gone(w, r, err)
		return
	}
	s.document(w, r, social.MediaType, socialArticle(p, s.site.BaseURL).Object(s.site.BaseURL))
}

// note finds the note in the address. False once it has answered.
func (s *server) note(w http.ResponseWriter, r *http.Request, store socialStore) (Note, bool) {
	list, err := store.Notes(r.Context(), social.NoteURI(s.site.BaseURL, r.PathValue("id")))
	if err != nil {
		s.fail(w, r, err)
		return Note{}, false
	}
	if len(list) == 0 {
		s.missing(w, r, http.StatusNotFound)
		return Note{}, false
	}
	return list[0], true
}

func (s *server) socialNote(w http.ResponseWriter, r *http.Request, _ social.Account, store socialStore) {
	if n, ok := s.note(w, r, store); ok {
		s.document(w, r, social.MediaType, json.RawMessage(n.Object))
	}
}

func (s *server) notePage(w http.ResponseWriter, r *http.Request, a social.Account, store socialStore) {
	at := social.NoteURI(s.site.BaseURL, r.PathValue("id"))
	if s.elsewhere(w, r, at) {
		return
	}
	if n, ok := s.note(w, r, store); ok {
		s.render(w, r, http.StatusOK, "note", page{Title: "A note · " + s.site.Title, Description: "By @" + a.Handle + "@" + social.Host(s.site.BaseURL),
			Canonical: s.site.BaseURL + r.URL.Path, Note: &n, ActivityURL: at, Body: template.HTML(n.HTML)}) // #nosec G203 -- written by social.paragraphs, which escapes
	}
}

// elsewhere sends a server that asks for the document instead of the page to it.
func (s *server) elsewhere(w http.ResponseWriter, r *http.Request, at string) bool {
	if !social.Wants(r.Header.Get("Accept")) {
		return false
	}
	if _, _, on := s.account(r.Context()); !on {
		return false
	}
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, at, http.StatusSeeOther)
	return true
}

// inbox takes a message from another server. Nothing is said about whether it is
// believed: that is found out later.
func (s *server) inbox(w http.ResponseWriter, r *http.Request, _ social.Account, store socialStore) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	heads, ok := social.Heads(r)
	if !ok {
		http.Error(w, "sign the request", http.StatusUnauthorized)
		return
	}
	var m struct {
		Type  string
		Actor any
	}
	actor := ""
	if json.Unmarshal(body, &m) == nil {
		switch a := m.Actor.(type) {
		case string:
			actor = a
		case map[string]any:
			actor, _ = a["id"].(string)
		}
	}
	if actor == "" || len(actor) > 2000 || strings.ContainsRune(actor, 0) {
		http.Error(w, "not an activity", http.StatusBadRequest)
		return
	}
	did, err := store.Receive(r.Context(), m.Type, actor, heads, body)
	switch {
	case err != nil:
		s.fail(w, r, err)
		return
	case did == "full":
		w.Header().Set("Retry-After", "900")
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	case did == "kept" && s.site.OnSubscribe != nil:
		s.site.OnSubscribe()
	}
	w.WriteHeader(http.StatusAccepted)
}

// recommendations lists other sites the owner likes. A page published under the
// same address wins, as it was there first.
func (s *server) recommendations(w http.ResponseWriter, r *http.Request) {
	if p, err := s.store.Get(r.Context(), "recommendations"); err == nil && p.Page {
		s.showPage(w, r, p)
		return
	}
	if len(s.settings(r.Context()).Sites) == 0 {
		s.missing(w, r, http.StatusNotFound)
		return
	}
	s.render(w, r, http.StatusOK, "recommendations", page{Title: "Recommended · " + s.site.Title, Description: "Sites " + s.site.Title + " recommends",
		Canonical: s.site.BaseURL + "/recommendations"})
}

// socialView is what a page shows about the blog on the social web.
type socialView struct {
	Handle        string
	Likes, Boosts int64
}

func (s *server) social(r *http.Request, p Post) *socialView {
	a, store, on := s.account(r.Context())
	if !on {
		return nil
	}
	v := &socialView{Handle: "@" + a.Handle + "@" + social.Host(s.site.BaseURL)}
	if p.ID != "" {
		var err error
		if v.Likes, v.Boosts, err = store.Reactions(r.Context(), p.ID); err != nil {
			s.log.WarnContext(r.Context(), "social figures unavailable", "err", err)
		}
	}
	return v
}
