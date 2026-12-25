package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/identity"
)

// Theme is the look the owner chose for the blog, or "" if they never did.
func (q Queries) Theme(ctx context.Context, ws identity.ID) (string, error) {
	var v string
	err := q.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, ws.String(), blog.ThemeSetting).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetTheme publishes the choice; the blog reads it on its next page.
func (q Queries) SetTheme(ctx context.Context, ws identity.ID, key string) error {
	_, err := q.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws.String(), blog.ThemeSetting, key)
	return err
}

type appearancePage struct {
	Themes  []blog.Theme
	Current string
	Site    *sitePage
	Own     []ownTheme
	One     *ownTheme
	Now     blog.Theme        // the one in use, for its settings
	Set     map[string]string // the choices made about it
	Effects []blog.Effect
	Effect  blog.EffectChoice
}

func (s *server) appearance(w http.ResponseWriter, r *http.Request, sess session) {
	msg := ""
	if r.URL.Query().Get("saved") != "" {
		msg = "Saved. The blog changes within a minute."
	}
	s.showAppearance(w, r, sess, http.StatusOK, msg, nil, "")
}

// showAppearance shows the page, with what the owner just typed if it was refused.
func (s *server) showAppearance(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, typed *blog.Settings, redirects string) {
	ctx := r.Context()
	v, err := s.svc.Data.SiteSettings(ctx, s.ws)
	var topics []string
	if err == nil {
		topics, err = s.svc.Data.Topics(ctx, s.ws)
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	own, err := s.ownThemes(ctx)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	now, err := s.current(ctx, own)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if typed != nil {
		v = *typed
	}
	site := settingsForm(v, topics)
	if typed != nil {
		site.Redirects = redirects
	}
	if site.Who, err = s.audiences(ctx, []audience{{Name: "Everybody"}, {Key: blog.AudienceVisitors, Name: "People who are not signed in"}}, v.AnnouncementFor); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.render(w, status, "appearance", page{Title: "Appearance", Email: sess.Email, CSRF: sess.CSRF, Section: "appearance", Part: "look", Message: msg,
		Appearance: &appearancePage{Themes: blog.Themes, Current: now.Key, Site: site, Own: own, Now: now, Set: now.Set(v.Options[now.Key]), Effects: blog.Effects, Effect: v.Effect}})
}

func (s *server) chooseTheme(w http.ResponseWriter, r *http.Request, sess session) {
	key := r.PostForm.Get("theme")
	own, err := s.ownThemes(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	i := slices.IndexFunc(own, func(t ownTheme) bool { return t.Key == key })
	if i >= 0 && own[i].Live == "" { // using it for the first time puts it live
		if own[i].Problem != "" {
			s.showTheme(w, sess, http.StatusUnprocessableEntity, "Not in use yet: "+own[i].Problem+".", own[i])
			return
		}
		if err := s.svc.Data.SaveTheme(r.Context(), s.ws, own[i].Slug, own[i].Draft, true); err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
	}
	if i < 0 && !blog.ValidTheme(key) {
		s.message(w, r, http.StatusBadRequest, sess, "No such theme", "Choose one from the list.", "")
		return
	}
	if err := s.svc.Data.SetTheme(r.Context(), s.ws, key); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/appearance?saved=1", http.StatusSeeOther)
}

func (s *server) saveEffect(w http.ResponseWriter, r *http.Request, sess session) {
	v, err := s.svc.Data.SiteSettings(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	v.Effect = blog.EffectChoice{Key: r.PostForm.Get("effect"), Always: r.PostForm.Get("when") == "always", Desk: r.PostForm.Get("desk") != ""}
	if err := v.Check(); err != nil {
		s.showAppearance(w, r, sess, http.StatusUnprocessableEntity, "Not saved: "+err.Error()+".", nil, "")
		return
	}
	s.done(w, r, sess, s.svc.Data.SetSiteSettings(r.Context(), s.ws, v), "/appearance?saved=1")
}
