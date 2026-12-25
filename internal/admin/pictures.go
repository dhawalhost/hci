package admin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/files"
	"github.com/dhawalhost/hci/internal/media"
)

type picturesPage struct {
	Items        []pictureRow
	All, Unused  int
	OnlyUnused   bool
	Used         string // room taken, in words
	Older, Newer string // addresses of the pages beside this one
}

type pictureRow struct {
	media.Picture
	In []pageLink
}

// About is the picture's shape and size in words.
func (p pictureRow) About() string {
	size := files.Bytes(p.Size)
	if p.Width == 0 {
		return size
	}
	return strconv.Itoa(p.Width) + " × " + strconv.Itoa(p.Height) + ", " + size
}

const picturesOnPage = 40

func (s *server) pictureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /pictures", s.signedIn(s.pictures))
	mux.HandleFunc("POST /pictures/{name}/remove", s.signedIn(s.removePicture))
}

func (s *server) pictures(w http.ResponseWriter, r *http.Request, sess session) {
	list, err := s.svc.Media.List(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	in, err := s.pictureUses(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	p := &picturesPage{All: len(list), OnlyUnused: r.URL.Query().Get("show") == "unused"}
	var room int64
	for _, x := range list {
		room += x.Size
		if len(in[x.Name]) == 0 {
			p.Unused++
		} else if p.OnlyUnused {
			continue
		}
		p.Items = append(p.Items, pictureRow{x, in[x.Name]})
	}
	p.Used = files.Bytes(room)
	at := func(page int) string {
		q := url.Values{}
		if p.OnlyUnused {
			q.Set("show", "unused")
		}
		if page > 0 {
			q.Set("page", strconv.Itoa(page))
		}
		if len(q) == 0 {
			return "/pictures"
		}
		return "/pictures?" + q.Encode()
	}
	last := max(0, (len(p.Items)-1)/picturesOnPage)
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	n = min(max(n, 0), last)
	if n > 0 {
		p.Newer = at(n - 1)
	}
	if n < last {
		p.Older = at(n + 1)
	}
	p.Items = p.Items[n*picturesOnPage : min((n+1)*picturesOnPage, len(p.Items))]
	s.render(w, http.StatusOK, "pictures", page{Title: "Pictures", Email: sess.Email, CSRF: sess.CSRF, Section: "files", Part: "pictures", Pictures: p,
		Message: told(r, map[string]string{"deleted": "Deleted. Browsers and caches that have it may keep it for a while."})})
}

// pictureUses finds where each uploaded picture is shown now: in the last, the
// published and the planned version of every post, in emails, and in the blog's own
// settings.
// Older versions of posts are left out.
func (s *server) pictureUses(ctx context.Context) (map[string][]pageLink, error) {
	rows, err := s.svc.Data.Pool.Query(ctx, `WITH places (at, title, body, late) AS (
			SELECT '/posts/' || a.id, COALESCE(NULLIF(r.document->'metadata'->>'title',''), a.slug, 'Untitled'), r.document::text, 0
				FROM content_assets a JOIN content_revisions r ON r.workspace_id=a.workspace_id AND r.id=a.head_revision_id WHERE a.workspace_id=$1 AND a.deleted_at IS NULL
			UNION ALL SELECT '/posts/' || p.asset_id, COALESCE(NULLIF(r.document->'metadata'->>'title',''), 'Untitled') || ' (as published)', r.document::text, 1
				FROM publications p JOIN content_revisions r ON r.workspace_id=p.workspace_id AND r.id=p.delivered_revision_id WHERE p.workspace_id=$1
			UNION ALL SELECT '/posts/' || w.asset_id, COALESCE(NULLIF(r.document->'metadata'->>'title',''), 'Untitled') || w.why, r.document::text, 1
				FROM (SELECT workspace_id, asset_id, revision_id, ' (planned)' AS why FROM scheduled_posts
					UNION ALL SELECT workspace_id, asset_id, revision_id, ' (waiting for approval)' FROM publication_requests WHERE status='pending') w
				JOIN content_revisions r ON r.workspace_id=w.workspace_id AND r.id=w.revision_id WHERE w.workspace_id=$1
			UNION ALL SELECT '/posts/' || asset_id, title || ' (private link)', cover || ' ' || html, 1 FROM draft_links WHERE workspace_id=$1 AND expires_at > now()
			UNION ALL SELECT '/automations/' || t.automation_id, t.subject, t.body, 0
				FROM newsletter_steps t JOIN newsletter_automations u ON u.id=t.automation_id WHERE u.workspace_id=$1
			UNION ALL SELECT '/newsletters/' || id, name, design::text, 0 FROM newsletters WHERE workspace_id=$1
			UNION ALL SELECT '/snippets', 'Snippet ' || name, body, 0 FROM snippets WHERE workspace_id=$1
			UNION ALL SELECT '/themes/' || slug, 'Theme ' || slug, css || ' ' || draft, 0 FROM own_themes WHERE workspace_id=$1
			UNION ALL SELECT '/team/' || id, COALESCE(NULLIF(name,''), 'Somebody on the team'), picture, 0 FROM staff WHERE workspace_id=$1
			UNION ALL SELECT '/appearance', 'The blog’s settings', value, 0 FROM site_keys WHERE workspace_id=$1)
		SELECT DISTINCT m[1], at, title, late FROM places CROSS JOIN LATERAL regexp_matches(body, '/media/([0-9a-f]{64}\.[a-z]+)', 'g') m ORDER BY late, title`, s.ws.String())
	if err != nil {
		return nil, err
	}
	out := map[string][]pageLink{}
	seen := map[[2]string]bool{}
	var name string
	var l pageLink
	var late int
	_, err = pgx.ForEachRow(rows, []any{&name, &l.Address, &l.Title, &late}, func() error {
		// Another version is worth a word only if the last one has dropped the picture.
		if key := [2]string{name, l.Address}; late == 0 || !seen[key] {
			seen[key] = true
			out[name] = append(out[name], l)
		}
		return nil
	})
	return out, err
}

func (s *server) removePicture(w http.ResponseWriter, r *http.Request, sess session) {
	if r.PostForm.Get("sure") != "1" {
		s.message(w, r, http.StatusUnprocessableEntity, sess, "Not deleted", "Tick the box to delete the picture.", "")
		return
	}
	if err := s.svc.Media.Remove(r.Context(), r.PathValue("name")); err != nil && !errors.Is(err, media.ErrNotFound) {
		s.fail(w, r, sess, err, "")
		return
	}
	to := "/pictures?did=deleted"
	if r.PostForm.Get("show") == "unused" {
		to += "&show=unused"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}
