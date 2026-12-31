package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
)

// SiteSettings are the owner's choices about the blog, with its redirects.
func (q Queries) SiteSettings(ctx context.Context, ws identity.ID) (blog.Settings, error) {
	var out blog.Settings
	for key, into := range map[string]any{blog.SettingsKey: &out, blog.RedirectsKey: &out.Redirects} {
		var v string
		err := q.Pool.QueryRow(ctx, `SELECT value FROM site_keys WHERE workspace_id=$1 AND name=$2`, ws.String(), key).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return out, err
		}
		if err := json.Unmarshal([]byte(v), into); err != nil {
			return out, err
		}
	}
	return out, nil
}

// SetSiteSettings publishes them; the blog reads them on its next page.
func (q Queries) SetSiteSettings(ctx context.Context, ws identity.ID, v blog.Settings) error {
	main, err := json.Marshal(v)
	if err != nil {
		return err
	}
	moved, err := json.Marshal(v.Redirects)
	if err != nil {
		return err
	}
	_, err = q.Pool.Exec(ctx, `INSERT INTO site_keys (workspace_id, name, value) VALUES ($1,$2,$3), ($1,$4,$5)
		ON CONFLICT (workspace_id, name) DO UPDATE SET value=EXCLUDED.value`, ws.String(), blog.SettingsKey, string(main), blog.RedirectsKey, string(moved))
	return err
}

// Topics lists the topics of the posts on the blog that readers see.
func (q Queries) Topics(ctx context.Context, ws identity.ID) ([]string, error) {
	tags, err := q.tags(ctx, ws)
	return blog.Labels(tags), err
}

// Choosable adds the hidden ones, for choosing posts by.
func (q Queries) Choosable(ctx context.Context, ws identity.ID) ([]string, error) {
	tags, err := q.tags(ctx, ws)
	hidden := slices.DeleteFunc(slices.Clone(tags), func(t string) bool { return !content.HiddenTag(t) })
	return append(blog.Labels(tags), hidden...), err
}

func (q Queries) tags(ctx context.Context, ws identity.ID) ([]string, error) {
	rows, err := q.Pool.Query(ctx, `SELECT DISTINCT t FROM owned_blog_posts p,
			jsonb_array_elements_text(CASE WHEN jsonb_typeof(p.document->'metadata'->'tags')='array' THEN p.document->'metadata'->'tags' ELSE '[]' END) t
		WHERE p.workspace_id=$1 AND p.removed_at IS NULL ORDER BY t LIMIT 200`, ws.String())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type sitePage struct {
	blog.Settings
	Fonts     []blog.Font
	Menu      []blog.Link // with empty rows to fill in
	Topics    []topicRow
	Redirects string
	Who       []audience // who the announcement can be for
}

type topicRow struct {
	Name string
	blog.TopicInfo
}

func settingsForm(v blog.Settings, topics []string) *sitePage {
	p := &sitePage{Settings: v, Fonts: blog.Fonts, Menu: append(append([]blog.Link{}, v.Menu...), make([]blog.Link, 3)...),
		Redirects: blog.FormatRedirects(v.Redirects)}
	for _, t := range topics {
		p.Topics = append(p.Topics, topicRow{t, v.Topics[t]})
	}
	return p
}

// picture reads one uploaded file and stores it. It returns old if none was chosen.
func (s *server) picture(r *http.Request, field, old string) (string, error) {
	if r.PostForm.Get(field+"_remove") != "" {
		old = ""
	}
	if s.svc.Media == nil || r.MultipartForm == nil || len(r.MultipartForm.File[field]) == 0 {
		return old, nil
	}
	h := r.MultipartForm.File[field][0]
	if h.Size == 0 {
		return old, nil
	}
	f, err := h.Open()
	if err != nil {
		return old, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, media.MaxBytes+1))
	if err != nil {
		return old, err
	}
	return s.svc.Media.Save(r.Context(), data)
}

func (s *server) saveSite(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	old, err := s.svc.Data.SiteSettings(ctx, s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	f := func(k string) string { return strings.Join(strings.Fields(r.PostForm.Get(k)), " ") }
	v := blog.Settings{Logo: old.Logo, LogoDark: old.LogoDark, Icon: old.Icon, SocialImage: old.SocialImage, HeadFont: f("head_font"), BodyFont: f("body_font"),
		Sites: old.Sites, Options: old.Options, Collections: old.Collections, Home: old.Home, Podcast: old.Podcast, Effect: old.Effect,
		Announcement: blog.Link{Label: f("announcement"), URL: f("announcement_url")}, AnnouncementFor: f("announcement_for"), Share: f("share") != "", Topics: map[string]blog.TopicInfo{}}
	if f("own_accent") != "" {
		v.Accent = strings.ToLower(f("accent"))
	}
	labels, urls := r.PostForm["menu_label"], r.PostForm["menu_url"]
	for i := range min(len(labels), len(urls)) {
		l := blog.Link{Label: strings.Join(strings.Fields(labels[i]), " "), URL: strings.TrimSpace(urls[i])}
		if l.Label != "" || l.URL != "" {
			v.Menu = append(v.Menu, l)
		}
	}
	var problem error
	for i, name := range r.PostForm["topic"] {
		n := strconv.Itoa(i)
		t := blog.TopicInfo{About: f("topic_about_" + n)}
		var err error
		if t.Cover, err = s.picture(r, "topic_cover_"+n, old.Topics[name].Cover); err != nil {
			problem = err
		}
		if t != (blog.TopicInfo{}) {
			v.Topics[name] = t
		}
	}
	// Topics not on the form, because no post uses them now, keep what was written.
	for name, t := range old.Topics {
		if _, set := v.Topics[name]; !set && !slices.Contains(r.PostForm["topic"], name) {
			v.Topics[name] = t
		}
	}
	for field, at := range map[string]*string{"logo": &v.Logo, "logo_dark": &v.LogoDark, "icon": &v.Icon, "social": &v.SocialImage} {
		if *at, err = s.picture(r, field, *at); err != nil {
			problem = err
		}
	}
	typed := r.PostForm.Get("redirects")
	v.Redirects, err = blog.ParseRedirects(typed)
	if problem == nil {
		problem = err
	}
	if problem == nil {
		problem = v.Check()
	}
	if problem != nil {
		if !errors.Is(problem, media.ErrType) && !errors.Is(problem, media.ErrTooLarge) {
			s.log.Info("site settings refused", "err", problem.Error())
		}
		msg := problem.Error()
		s.showAppearance(w, r, sess, http.StatusUnprocessableEntity, "Not saved: "+msg+".", &v, typed)
		return
	}
	if err := s.svc.Data.SetSiteSettings(ctx, s.ws, v); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if v.Icon != old.Icon || v.SocialImage != old.SocialImage { // the pictures of the account on the social web
		s.socialChanged(ctx)
		s.wake()
	}
	http.Redirect(w, r, "/appearance?saved=1", http.StatusSeeOther)
}
