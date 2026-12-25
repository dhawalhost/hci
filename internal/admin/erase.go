package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

type erasePage struct {
	Action, Base string
	Versions     int
	Comments     int
	Emailed      bool
	Synced       bool     // a file elsewhere can bring it back
	Live         []target // must be taken down first
	Stuck        []target // cannot be taken down from here
}

// eraseRoutes let an owner delete a post for good.
func (s *server) eraseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /posts/{id}/delete", s.signedIn(func(w http.ResponseWriter, r *http.Request, sess session) {
		if id, ok := s.pathPost(w, r, sess); ok {
			s.showErase(w, r, sess, id, http.StatusOK, "")
		}
	}))
	mux.HandleFunc("POST /posts/{id}/delete", s.signedIn(s.erase))
}

func (s *server) showErase(w http.ResponseWriter, r *http.Request, sess session, id identity.ID, status int, msg string) {
	asset, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	p := &erasePage{Action: e.Action, Base: head.ID.String(), Versions: len(e.History)}
	if p.Live, p.Stuck, err = s.holding(r.Context(), e.Targets); err == nil {
		err = s.svc.Data.Pool.QueryRow(r.Context(), `WITH posts AS (SELECT DISTINCT o.post_id AS id FROM publication_operations p JOIN owned_blog_applied_ops o ON o.ref=p.id WHERE p.workspace_id=$1 AND p.asset_id=$2)
			SELECT (SELECT count(*) FROM comments c JOIN posts ON c.post_id=posts.id WHERE c.workspace_id=$1 AND NOT c.gone),
				EXISTS (SELECT 1 FROM newsletter_issues i WHERE i.workspace_id=$1 AND (i.post_id=$2 OR i.post_id IN (SELECT id FROM posts))),
				EXISTS (SELECT 1 FROM content_sources c WHERE c.workspace_id=$1 AND c.asset_id=$2)`, s.ws.String(), id.String()).Scan(&p.Comments, &p.Emailed, &p.Synced)
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.render(w, status, "erase", page{Title: asset.Title, Email: sess.Email, CSRF: sess.CSRF, Message: msg, Erase: p})
}

// holding sorts the places that have the post, or may have it, by whether it can
// be taken down from here.
func (s *server) holding(ctx context.Context, all []target) (live, stuck []target, err error) {
	dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range all {
		if !t.Exists && t.Status != publishing.StatusUnknown {
			continue
		}
		var can publishing.Capabilities
		if i := slices.IndexFunc(dests, func(d publishing.Destination) bool { return d.ID == t.ID }); i >= 0 {
			if err := json.Unmarshal(dests[i].Capabilities, &can); err != nil {
				return nil, nil, err
			}
		}
		if can.Delete || !t.Copy {
			live = append(live, t)
		} else {
			stuck = append(stuck, t)
		}
	}
	return live, stuck, nil
}

func (s *server) erase(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	refuse := func(status int, msg string) { s.showErase(w, r, sess, id, status, msg) }
	_, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	_, stuck, err := s.holding(r.Context(), e.Targets)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if r.PostForm.Get("sure") != "1" {
		refuse(http.StatusUnprocessableEntity, "Nothing was deleted. Tick the box to say you are sure.")
		return
	}
	if r.PostForm.Get("base") != head.ID.String() {
		refuse(http.StatusConflict, "Nothing was deleted. Somebody saved a new version after you opened this page.")
		return
	}
	removed := []string{}
	for _, t := range stuck {
		if !slices.Contains(r.PostForm["removed"], t.ID.String()) {
			refuse(http.StatusUnprocessableEntity, "Nothing was deleted. Remove the post on "+t.Name+" first, then tick the box that says so.")
			return
		}
		removed = append(removed, t.ID.String())
	}
	by, _ := actor(sess)
	var said string
	// The log line is written with the deletion, so neither happens without the other.
	// It does not name the post: the title may be what had to go.
	err = pgx.BeginFunc(r.Context(), s.svc.Data.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `SELECT erase_asset($1,$2,$3)`, s.ws.String(), id.String(), removed).Scan(&said); err != nil || said != "deleted" {
			return err
		}
		_, err := tx.Exec(r.Context(), `INSERT INTO audit_events (id, workspace_id, actor_type, actor_id, action, resource_type, resource_id, request_id)
			VALUES ($1,$2,$3,$4,'asset.erased','asset',$5,'admin')`, newID().String(), s.ws.String(), by.Type, by.ID, id.String())
		return err
	})
	switch {
	case err != nil:
		s.fail(w, r, sess, err, "")
	case said == "deleted":
		http.Redirect(w, r, "/?erased=1", http.StatusSeeOther)
	case said == "live":
		refuse(http.StatusConflict, "Nothing was deleted. Take the post down everywhere first.")
	case said == "busy":
		refuse(http.StatusConflict, "Nothing was deleted. Something is still being sent about this post. Try again in a minute.")
	default:
		s.fail(w, r, sess, errors.New("erase_asset: "+said), "")
	}
}
