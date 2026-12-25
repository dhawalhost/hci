package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
)

// Collections and the home page, the podcast, and the language of the blog. Each
// is a page beside Appearance.

type ownSitePage struct {
	Collections []blog.Collection // with an empty one to fill in
	Home        string
	Pages       []sitePageRow

	Podcast    blog.Podcast
	Categories []string
	Topics     []string
	Episodes   int

	Lang    string
	Langs   []langRow
	Other   bool // a language with no translation of ours
	Phrases []phraseRow
	Left    int // phrases still in English
}

type sitePageRow struct{ Slug, Title string }

type langRow struct{ Key, Name string }

type phraseRow struct{ English, Ours, Said string }

// languages have a translation that comes with the blog.
var languages = []langRow{{"en", "English"}, {"es", "Español"}, {"fr", "Français"}, {"de", "Deutsch"}}

func (s *server) ownSiteRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /collections", s.signedIn(s.collections))
	mux.HandleFunc("POST /collections", s.signedIn(s.saveCollections))
	mux.HandleFunc("GET /podcast", s.signedIn(s.podcast))
	mux.HandleFunc("POST /podcast", s.signedIn(s.savePodcast))
	mux.HandleFunc("GET /language", s.signedIn(s.language))
	mux.HandleFunc("POST /language", s.signedIn(s.saveLanguage))
}

func (s *server) ownSite(w http.ResponseWriter, sess session, status int, part, title, msg string, p *ownSitePage) {
	s.render(w, status, part, page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Section: "appearance", Part: part, Message: msg, OwnSite: p})
}

const changesSoon = "Saved. The blog changes within a minute."

// Pages lists the pages that are on the blog.
func (q Queries) Pages(ctx context.Context, ws identity.ID) ([]sitePageRow, error) {
	rows, err := q.Pool.Query(ctx, `SELECT slug, title FROM owned_blog_posts
		WHERE workspace_id=$1 AND removed_at IS NULL AND document->'metadata'->>'kind'='page' ORDER BY title, slug LIMIT 200`, ws.String())
	return collect(rows, err, func(r pgx.Rows, v *sitePageRow) error { return r.Scan(&v.Slug, &v.Title) })
}

// PageAt reports whether a page, published or not, has this address.
func (q Queries) PageAt(ctx context.Context, ws identity.ID, slug string) (found bool, err error) {
	err = q.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM content_assets a JOIN content_revisions r ON r.workspace_id=a.workspace_id AND r.id=a.head_revision_id
		WHERE a.workspace_id=$1 AND a.slug=$2 AND a.deleted_at IS NULL AND r.document->'metadata'->>'kind'='page')`, ws.String(), slug).Scan(&found)
	return found, err
}

// siteProblem says what is wrong with v, on its own and beside the pages there are.
func (q Queries) siteProblem(ctx context.Context, ws identity.ID, v blog.Settings) (string, error) {
	if err := v.Check(); err != nil {
		return err.Error(), nil
	}
	for _, c := range v.Collections {
		if found, err := q.PageAt(ctx, ws, c.Path); err != nil {
			return "", err
		} else if found {
			return "a page already has the address /" + c.Path, nil
		}
	}
	if v.Home != "" {
		pages, err := q.Pages(ctx, ws)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(pages, func(p sitePageRow) bool { return p.Slug == v.Home }) {
			return "the page for the home page is not on the blog", nil
		}
	}
	return "", nil
}

func (s *server) collections(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.SiteSettings(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.showCollections(w, r, sess, http.StatusOK, told(r, map[string]string{"saved": changesSoon}), v)
}

func (s *server) showCollections(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, v blog.Settings) {
	pages, err1 := s.svc.Data.Pages(r.Context(), s.ws)
	topics, err2 := s.svc.Data.Choosable(r.Context(), s.ws)
	if err := errors.Join(err1, err2); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.ownSite(w, sess, status, "collections", "Collections", msg, &ownSitePage{Home: v.Home, Pages: pages, Topics: topics,
		Collections: append(slices.Clone(v.Collections), blog.Collection{})})
}

func (s *server) saveCollections(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	v, err := s.svc.Data.SiteSettings(ctx, s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	titles, paths, texts, topics := r.PostForm["title"], r.PostForm["path"], r.PostForm["about"], r.PostForm["topics"]
	v.Collections, v.Home = nil, r.PostForm.Get("home")
	for i := range min(len(titles), len(paths), len(texts), len(topics)) {
		n := strconv.Itoa(i)
		c := blog.Collection{Title: strings.Join(strings.Fields(titles[i]), " "), Path: strings.Trim(strings.TrimSpace(paths[i]), "/"), About: strings.Join(strings.Fields(texts[i]), " "),
			Oldest: r.PostForm.Get("oldest_"+n) != "", Apart: r.PostForm.Get("apart_"+n) != ""}
		for _, t := range strings.Split(topics[i], ",") {
			if t = strings.TrimSpace(t); t != "" && !slices.Contains(c.Topics, t) {
				c.Topics = append(c.Topics, t)
			}
		}
		if c.Title == "" && c.Path == "" {
			continue // cleared, or never filled in
		}
		if c.Path == "" {
			c.Path = slugify(c.Title)
		}
		v.Collections = append(v.Collections, c)
	}
	problem, err := s.svc.Data.siteProblem(ctx, s.ws, v)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if problem != "" {
		s.showCollections(w, r, sess, http.StatusUnprocessableEntity, "Not saved: "+problem+".", v)
		return
	}
	s.done(w, r, sess, s.svc.Data.SetSiteSettings(ctx, s.ws, v), "/collections?did=saved")
}

func (s *server) podcast(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.SiteSettings(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.showPodcast(w, r, sess, http.StatusOK, told(r, map[string]string{"saved": changesSoon}), v.Podcast)
}

func (s *server) showPodcast(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, v blog.Podcast) {
	p := &ownSitePage{Podcast: v, Categories: blog.PodcastCategories}
	var err error
	if p.Topics, err = s.svc.Data.Choosable(r.Context(), s.ws); err == nil {
		err = s.svc.Data.Pool.QueryRow(r.Context(), `SELECT count(*) FROM owned_blog_posts p LEFT JOIN owned_blog_members m ON m.workspace_id=p.workspace_id AND m.post_id=p.id
			WHERE p.workspace_id=$1 AND p.removed_at IS NULL AND (p.html LIKE '%<audio %' OR m.lead || m.rest LIKE '%<audio %')`, s.ws.String()).Scan(&p.Episodes)
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.ownSite(w, sess, status, "podcast", "Podcast", msg, p)
}

func (s *server) savePodcast(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.SiteSettings(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	on := func(k string) bool { return r.PostForm.Get(k) != "" }
	p := blog.Podcast{On: on("on"), Title: oneLineOf(r, "title"), About: strings.TrimSpace(r.PostForm.Get("about")), Category: r.PostForm.Get("category"),
		Topic: r.PostForm.Get("topic"), Explicit: on("explicit")}
	p.Cover, err = s.picture(r, "cover", v.Podcast.Cover)
	if err != nil && !errors.Is(err, media.ErrType) && !errors.Is(err, media.ErrTooLarge) {
		s.fail(w, r, sess, err, "")
		return
	}
	v.Podcast = p
	if err == nil {
		err = v.Check()
	}
	if err != nil {
		s.showPodcast(w, r, sess, http.StatusUnprocessableEntity, "Not saved: "+err.Error()+".", p)
		return
	}
	s.done(w, r, sess, s.svc.Data.SetSiteSettings(r.Context(), s.ws, v), "/podcast?did=saved")
}

// Words is the language of the blog and what the owner wrote in it.
func (q Queries) Words(ctx context.Context, ws identity.ID) (out blog.Words, err error) {
	var v string
	err = q.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, ws.String(), blog.WordsKey).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(v), &out)
	}
	return out, err
}

func (q Queries) SetWords(ctx context.Context, ws identity.ID, v blog.Words) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = q.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws.String(), blog.WordsKey, string(raw))
	return err
}

func (s *server) language(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.Words(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.showLanguage(w, sess, http.StatusOK, told(r, map[string]string{"saved": changesSoon}), v)
}

func (s *server) showLanguage(w http.ResponseWriter, sess session, status int, msg string, v blog.Words) {
	p := &ownSitePage{Lang: v.Tag(), Langs: languages}
	p.Other = !slices.ContainsFunc(languages, func(l langRow) bool { return l.Key == p.Lang })
	ours := blog.Bundled(p.Lang)
	for _, en := range blog.Phrases() {
		p.Phrases = append(p.Phrases, phraseRow{en, ours[en], v.Say[en]})
		if ours[en] == "" && v.Say[en] == "" && !strings.HasPrefix(p.Lang, "en") {
			p.Left++
		}
	}
	s.ownSite(w, sess, status, "language", "Language", msg, p)
}

func (s *server) saveLanguage(w http.ResponseWriter, r *http.Request, sess session) {
	v := blog.Words{Lang: strings.TrimSpace(r.PostForm.Get("lang")), Say: map[string]string{}}
	if v.Lang == "other" {
		if v.Lang = strings.TrimSpace(r.PostForm.Get("other")); v.Lang == "" {
			v.Lang = "other" // Check refuses it
		}
	}
	was, err := s.svc.Data.Words(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	known, ours := blog.Phrases(), blog.Bundled(v.Lang)
	phrases, said := r.PostForm["phrase"], r.PostForm["say"]
	for i := range min(len(phrases), len(said)) {
		if to := strings.TrimSpace(said[i]); to != "" && to != ours[phrases[i]] && slices.Contains(known, phrases[i]) {
			v.Say[phrases[i]] = to
		}
	}
	about(w, v.Tag())
	if v.Lang == "other" {
		err = errors.New("give the language as a short code, such as pt-BR")
	} else {
		err = v.Check()
	}
	if err != nil {
		s.showLanguage(w, sess, http.StatusUnprocessableEntity, "Not saved: "+err.Error()+".", v)
		return
	}
	if v.Lang != was.Lang && len(was.Say) > 0 && len(v.Say) > 0 && r.PostForm.Get("keep") == "" {
		v.Say = map[string]string{} // they were in the other language
	}
	s.done(w, r, sess, s.svc.Data.SetWords(r.Context(), s.ws, v), "/language?did=saved")
}

// ---- the team's bar on the blog ------------------------------------------------

func (s *server) barRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /open", s.signedIn(s.open))
	mux.HandleFunc("POST /me/bar", s.signedIn(s.makeBar))
}

// makeBar gives a link that shows the bar in the browser that opens it.
func (s *server) makeBar(w http.ResponseWriter, r *http.Request, sess session) {
	if sess.Who.ID == 0 || s.svc.BlogURL == "" {
		s.message(w, r, http.StatusConflict, sess, "Not possible now", "This editor does not know the address of the blog.", "")
		return
	}
	secret := token()
	if _, err := s.svc.Data.Pool.Exec(r.Context(), `WITH old AS (DELETE FROM staff_passes WHERE expires_at < now())
		INSERT INTO staff_passes (hash, workspace_id, staff_id, editor) VALUES ($1,$2,$3,$4)`,
		blog.HashSecret(secret), s.ws.String(), sess.Who.ID, s.base.Scheme+"://"+s.base.Host); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.renderMember(w, sess, http.StatusOK, "", sess.Who, s.mailSite().Base+"/staff/"+secret)
}

// open finds the post behind an address of the blog.
func (s *server) open(w http.ResponseWriter, r *http.Request, sess session) {
	at := r.URL.Query().Get("at")
	slug := at[strings.LastIndexByte(at, '/')+1:]
	var id string
	err := s.svc.Data.Pool.QueryRow(r.Context(), `SELECT p.asset_id FROM owned_blog_posts b
		JOIN destinations d ON d.workspace_id=b.workspace_id AND d.id=b.destination_id AND d.kind=$3
		JOIN publications p ON p.workspace_id=b.workspace_id AND p.destination_id=b.destination_id AND p.remote_content_id=b.id::text
		WHERE b.workspace_id=$1 AND b.slug=$2 AND b.removed_at IS NULL LIMIT 1`, s.ws.String(), slug, ownedblog.Kind).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "No post of yours is at that address.", "")
		return
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/posts/"+id, http.StatusSeeOther)
}
