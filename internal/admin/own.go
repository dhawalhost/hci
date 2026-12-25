package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
)

// Themes the owner writes: a stylesheet over one of the blog's own layouts. The
// text is kept as a draft until it is put live, whatever is wrong with it.

type ownTheme struct {
	blog.Theme
	Slug, Live, Draft string // Live is empty until it was put live once
	Updated           time.Time
	Problem           string // why the draft cannot go live
	Warnings          []string
	Preview           string // where the draft can be seen
	Used              bool
}

// Waiting reports whether the draft differs from what readers get.
func (t ownTheme) Waiting() bool { return t.Live != t.Draft }

func (q Queries) OwnThemes(ctx context.Context, ws identity.ID) ([]ownTheme, error) {
	rows, err := q.Pool.Query(ctx, `SELECT slug, css, draft, updated_at FROM own_themes WHERE workspace_id=$1 ORDER BY slug`, ws.String())
	return collect(rows, err, func(r pgx.Rows, v *ownTheme) error { return r.Scan(&v.Slug, &v.Live, &v.Draft, &v.Updated) })
}

// SaveTheme keeps the draft, and gives it to readers if live is set.
func (q Queries) SaveTheme(ctx context.Context, ws identity.ID, slug, draft string, live bool) error {
	_, err := q.Pool.Exec(ctx, `INSERT INTO own_themes AS t (workspace_id, slug, draft, css) VALUES ($1,$2,$3,CASE WHEN $4 THEN $3 ELSE '' END)
		ON CONFLICT (workspace_id, slug) DO UPDATE SET draft=$3, css=CASE WHEN $4 THEN $3 ELSE t.css END, updated_at=now()`, ws.String(), slug, draft, live)
	return err
}

func (q Queries) RemoveTheme(ctx context.Context, ws identity.ID, slug string) error {
	_, err := q.Pool.Exec(ctx, `DELETE FROM own_themes WHERE workspace_id=$1 AND slug=$2`, ws.String(), slug)
	return err
}

func (s *server) themeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /appearance/options", s.signedIn(s.saveOptions))
	mux.HandleFunc("POST /appearance/effect", s.signedIn(s.saveEffect))
	mux.HandleFunc("POST /themes", s.signedIn(s.addTheme))
	mux.HandleFunc("GET /themes/{slug}", s.signedIn(s.themePage))
	mux.HandleFunc("GET /themes/{slug}/theme.css", s.signedIn(s.downloadTheme))
	mux.HandleFunc("POST /themes/{slug}", s.signedIn(s.saveTheme))
	mux.HandleFunc("POST /themes/{slug}/remove", s.signedIn(s.removeTheme))
}

// ownThemes reads the owner's themes with what is known about each.
func (s *server) ownThemes(ctx context.Context) ([]ownTheme, error) {
	list, err := s.svc.Data.OwnThemes(ctx, s.ws)
	if err != nil {
		return nil, err
	}
	used, err := s.svc.Data.Theme(ctx, s.ws)
	for i := range list {
		list[i].look(s.mailSite().Base)
		list[i].Used = list[i].Key == used
	}
	return list, err
}

func (t *ownTheme) look(base string) {
	var err error
	t.Problem, t.Preview = "", ""
	if t.Theme, t.Warnings, err = blog.ReadTheme(t.Slug, t.Draft); err != nil {
		t.Problem = err.Error()
	} else if base != "" {
		t.Preview = base + "/?" + url.Values{"theme": {t.Key}, "draft": {blog.StyleHash(t.Draft)}}.Encode()
	}
}

// theme finds one of the owner's themes, or answers that there is none.
func (s *server) ownTheme(w http.ResponseWriter, r *http.Request, sess session) (ownTheme, bool) {
	list, err := s.ownThemes(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return ownTheme{}, false
	}
	for _, t := range list {
		if t.Slug == r.PathValue("slug") {
			return t, true
		}
	}
	s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such theme.", r.PostForm.Get("css"))
	return ownTheme{}, false
}

func (s *server) themePage(w http.ResponseWriter, r *http.Request, sess session) {
	if t, ok := s.ownTheme(w, r, sess); ok {
		s.showTheme(w, sess, http.StatusOK, told(r, map[string]string{"added": "Added. Nobody sees it until you use it.", "saved": "Saved as a draft. Readers do not see it yet.",
			"live": "Live. The blog changes within a minute."}), t)
	}
}

func (s *server) showTheme(w http.ResponseWriter, sess session, status int, msg string, t ownTheme) {
	s.render(w, status, "theme", page{Title: t.Name, Email: sess.Email, CSRF: sess.CSRF, Section: "appearance", Message: msg, Appearance: &appearancePage{One: &t}})
}

// addTheme starts one from a file, or from a small example.
func (s *server) addTheme(w http.ResponseWriter, r *http.Request, sess session) {
	refuse := func(why string) {
		s.showAppearance(w, r, sess, http.StatusUnprocessableEntity, "Not added: "+why+".", nil, "")
	}
	css, name := "", oneLineOf(r, "name")
	if r.MultipartForm != nil && len(r.MultipartForm.File["file"]) > 0 && r.MultipartForm.File["file"][0].Size > 0 {
		f, err := r.MultipartForm.File["file"][0].Open()
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		defer func() { _ = f.Close() }()
		raw, err := io.ReadAll(io.LimitReader(f, blog.MaxTheme+1))
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		css = lines(string(raw))
		t, _, err := blog.ReadTheme("new", css)
		if err != nil {
			refuse(err.Error())
			return
		}
		name = t.Name
	} else {
		layout := r.PostForm.Get("layout")
		if name == "" || !blog.ValidTheme(layout) {
			refuse("give it a name and choose a layout, or choose a file")
			return
		}
		css = blog.StarterTheme(name, layout)
	}
	slug := slugify(name)
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if !blog.ValidThemeSlug(slug) {
		refuse("the name needs some letters from a to z or numbers, for its address")
		return
	}
	list, err := s.svc.Data.OwnThemes(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, t := range list {
		if t.Slug == slug {
			refuse("there is a theme with that name. Open it to change it")
			return
		}
	}
	if len(list) >= 20 {
		refuse("there can be 20 themes. Remove one first")
		return
	}
	about(w, name)
	s.done(w, r, sess, s.svc.Data.SaveTheme(r.Context(), s.ws, slug, css, false), "/themes/"+slug+"?did=added")
}

func lines(s string) string {
	return strings.ReplaceAll(strings.TrimPrefix(s, "\ufeff"), "\r\n", "\n")
}

func (s *server) saveTheme(w http.ResponseWriter, r *http.Request, sess session) {
	t, ok := s.ownTheme(w, r, sess)
	if !ok {
		return
	}
	t.Draft = lines(r.PostForm.Get("css"))
	t.look(s.mailSite().Base)
	about(w, t.Name)
	if len(t.Draft) > blog.MaxTheme || strings.ContainsRune(t.Draft, 0) {
		s.showTheme(w, sess, http.StatusUnprocessableEntity, "Not saved: "+t.Problem+".", t)
		return
	}
	live := r.PostForm.Get("do") == "live"
	if err := s.svc.Data.SaveTheme(r.Context(), s.ws, t.Slug, t.Draft, live && t.Problem == ""); err != nil {
		s.fail(w, r, sess, err, t.Draft)
		return
	}
	if live && t.Problem != "" {
		s.showTheme(w, sess, http.StatusUnprocessableEntity, "Saved as a draft, but not live: "+t.Problem+".", t)
		return
	}
	did := "saved"
	if live {
		did = "live"
		if r.PostForm.Get("use") != "" {
			if err := s.svc.Data.SetTheme(r.Context(), s.ws, t.Key); err != nil {
				s.fail(w, r, sess, err, "")
				return
			}
		}
	}
	http.Redirect(w, r, "/themes/"+t.Slug+"?did="+did, http.StatusSeeOther)
}

func (s *server) downloadTheme(w http.ResponseWriter, r *http.Request, sess session) {
	if t, ok := s.ownTheme(w, r, sess); ok {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.css"`, t.Slug))
		_, _ = io.WriteString(w, t.Draft)
	}
}

func (s *server) removeTheme(w http.ResponseWriter, r *http.Request, sess session) {
	t, ok := s.ownTheme(w, r, sess)
	if !ok {
		return
	}
	about(w, t.Name)
	if t.Used {
		s.showTheme(w, sess, http.StatusConflict, "Your blog uses this theme. Choose another one first.", t)
		return
	}
	s.done(w, r, sess, s.svc.Data.RemoveTheme(r.Context(), s.ws, t.Slug), "/appearance?saved=1")
}

// current is the theme the blog uses.
func (s *server) current(ctx context.Context, own []ownTheme) (blog.Theme, error) {
	key, err := s.svc.Data.Theme(ctx, s.ws)
	if t, ok := blog.ThemeNamed(key); ok {
		return t, err
	}
	for _, o := range own {
		if o.Key == key {
			if t, _, bad := blog.ReadTheme(o.Slug, o.Live); bad == nil {
				return t, err
			}
		}
	}
	return blog.Themes[0], err
}

func (s *server) saveOptions(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	own, err1 := s.ownThemes(ctx)
	t, err2 := s.current(ctx, own)
	v, err3 := s.svc.Data.SiteSettings(ctx, s.ws)
	if err := errors.Join(err1, err2, err3); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if r.PostForm.Get("theme") != t.Key {
		s.showAppearance(w, r, sess, http.StatusConflict, "Not saved: the blog uses another theme now. These are its settings.", nil, "")
		return
	}
	chosen := map[string]string{}
	for _, o := range t.Options {
		chosen[o.Key] = r.PostForm.Get("option_" + o.Key)
	}
	if v.Options == nil {
		v.Options = map[string]map[string]string{}
	}
	v.Options[t.Key] = t.Set(chosen)
	s.done(w, r, sess, s.svc.Data.SetSiteSettings(ctx, s.ws, v), "/appearance?saved=1")
}
