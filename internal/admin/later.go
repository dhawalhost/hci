package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata" // the image has no time zone files

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/schedule"
	"github.com/dhawalhost/hci/internal/staff"
)

// plan is a post waiting for its time, as the editor shows it.
type plan struct {
	At      time.Time
	Places  []string // names
	Email   bool
	Version int64
	Stale   bool // a newer version exists, which will not go out
	Problem string
}

const (
	draftLinkLife = 14 * 24 * time.Hour
	maxAhead      = 2 * 365 * 24 * time.Hour
)

func (s *server) book() schedule.Book { return schedule.Book{Pool: s.svc.Data.Pool} }

// later adds to the editor what is planned and shared.
func (s *server) later(ctx context.Context, e *editorPage, id identity.ID) error {
	if s.svc.Data.Pool == nil {
		return nil
	}
	item, found, err := s.book().Get(ctx, s.ws.String(), id.String())
	if err != nil {
		return err
	}
	if found {
		p := &plan{At: item.At.UTC(), Email: item.Email, Problem: item.Problem, Stale: item.Revision != e.Base}
		for _, h := range e.History {
			if h.ID.String() == item.Revision {
				p.Version = h.Sequence
			}
		}
		for _, t := range e.Targets {
			for _, d := range item.Destinations {
				if d == t.ID.String() {
					p.Places = append(p.Places, t.Name)
				}
			}
		}
		e.Plan = p
	}
	var until time.Time
	err = s.svc.Data.Pool.QueryRow(ctx, `SELECT expires_at FROM draft_links WHERE workspace_id=$1 AND asset_id=$2 AND expires_at > now()`,
		s.ws.String(), id.String()).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		e.Shared = &until
	}
	return err
}

// follow keeps the plan and the private link on the version just saved by somebody
// who may publish. A contributor's, an assistant's or a sync's edit does not move
// them: that would send out what nobody has read.
func (s *server) follow(ctx context.Context, sess session, id, revision identity.ID, f form, html string) error {
	if s.svc.Data.Pool == nil || revision.IsZero() || sess.Who.Role < staff.Author {
		return nil
	}
	if err := s.book().Follow(ctx, s.ws.String(), id.String(), revision.String(), sess.Who.Role >= staff.Editor); err != nil {
		return err
	}
	_, err := s.svc.Data.Pool.Exec(ctx, `UPDATE draft_links SET title=$3, description=$4, cover=$5, html=$6, updated_at=now()
		WHERE workspace_id=$1 AND asset_id=$2`, s.ws.String(), id.String(), f.Title, f.Description, f.Cover, html)
	return err
}

// settled takes the places just published or taken down by hand out of the plan.
func (s *server) settled(ctx context.Context, id identity.ID, chosen []target) error {
	if s.svc.Data.Pool == nil {
		return nil
	}
	var places []string
	blog := false
	for _, t := range chosen {
		places = append(places, t.ID.String())
		blog = blog || !t.Copy
	}
	return s.book().Sent(ctx, s.ws.String(), id.String(), places, blog)
}

// moment reads the time the writer chose, in the zone their browser named.
func moment(at, zone string) (time.Time, error) {
	loc := time.UTC
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil || zone == "Local" {
			return time.Time{}, errors.New("unknown time zone")
		}
		loc = l
	}
	return time.ParseInLocation("2006-01-02T15:04", at, loc)
}

func (s *server) setTime(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	asset, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	refuse := func(msg string) { s.show(w, sess, http.StatusUnprocessableEntity, asset.Title, msg, e) }
	at, err := moment(r.PostForm.Get("at"), r.PostForm.Get("zone"))
	now := time.Now()
	switch {
	case err != nil:
		refuse("Choose a day and a time.")
		return
	case !at.After(now):
		refuse("That time has passed. Choose a later one, or publish now.")
		return
	case at.After(now.Add(maxAhead)):
		refuse("Choose a time within two years.")
		return
	case r.PostForm.Get("base") != head.ID.String():
		refuse("The post changed after you opened this page. Check the text, then set the time.")
		return
	}
	item := schedule.Item{Workspace: s.ws.String(), Asset: id.String(), Revision: head.ID.String(), At: at,
		Draft: r.PostForm.Get("draft") != "", Email: r.PostForm.Get("email") != "" && !e.Form.Page && sess.Who.Role >= staff.Editor}
	_, act := actor(sess)
	item.Actor = act.ID
	wanted := r.PostForm["destination"]
	onBlog := false
	for _, t := range e.Targets {
		for _, d := range wanted {
			if d == t.ID.String() {
				item.Destinations = append(item.Destinations, d)
				onBlog = onBlog || !t.Copy
			}
		}
	}
	if len(item.Destinations) == 0 || len(item.Destinations) != len(wanted) {
		refuse("Choose where to publish.")
		return
	}
	if item.Email {
		item.Mail = planOf(r.PostForm)
	}
	if item.Email && !onBlog {
		refuse("An email links to the post on your blog, so tick the blog too.")
		return
	}
	closed, err := s.closed(r.Context(), head.Document)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if closed {
		refuse(accountsFirst)
		return
	}
	if err := s.book().Put(r.Context(), item); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if s.svc.Wake != nil {
		s.svc.Wake()
	}
	http.Redirect(w, r, "/posts/"+id.String()+"?planned=1", http.StatusSeeOther)
}

func (s *server) cancelTime(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	if err := s.book().Cancel(r.Context(), s.ws.String(), id.String()); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/posts/"+id.String()+"?cancelled=1", http.StatusSeeOther)
}

// shareDraft makes a new private link and stops the old one.
func (s *server) shareDraft(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	asset, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(secret)
	sum := sha256.Sum256([]byte(token))
	until := time.Now().Add(draftLinkLife)
	m := head.Document.Metadata
	if _, err := s.svc.Data.Pool.Exec(r.Context(), `INSERT INTO draft_links (workspace_id, asset_id, token_hash, title, description, cover, html, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (workspace_id, asset_id) DO UPDATE SET token_hash=EXCLUDED.token_hash, title=EXCLUDED.title,
		description=EXCLUDED.description, cover=EXCLUDED.cover, html=EXCLUDED.html, updated_at=now(), expires_at=EXCLUDED.expires_at`,
		s.ws.String(), id.String(), hex.EncodeToString(sum[:]), m.Title, m.Description, m.Cover, ownedblog.Render(head.Document), until); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	e.DraftURL, e.Shared = strings.TrimRight(s.svc.BlogURL, "/")+"/preview/"+token, &until
	s.show(w, sess, http.StatusOK, asset.Title, "The private link is ready. Copy it now: it is not shown again.", e)
}

func (s *server) unshareDraft(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	if _, err := s.svc.Data.Pool.Exec(r.Context(), `DELETE FROM draft_links WHERE workspace_id=$1 AND asset_id=$2`, s.ws.String(), id.String()); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/posts/"+id.String()+"?unshared=1", http.StatusSeeOther)
}
