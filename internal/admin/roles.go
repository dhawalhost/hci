package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/staff"
)

// needed is the least role a page or action asks for. What is not listed is for
// administrators, so a page somebody forgets to add here is closed, not open.
var needed = map[string]staff.Role{}

func init() {
	for role, patterns := range map[staff.Role][]string{
		// Under /posts/{id} these are for a person's own posts only, below editor: see may.
		staff.Contributor: {"GET /{$}", "GET /go.json", "GET /new", "POST /new", "GET /posts/{id}", "POST /posts/{id}", "POST /posts/{id}/ask", "POST /posts/{id}/here",
			"POST /media", "GET /media/{name}", "POST /files", "GET /files/{id}/{name}", "POST /unfurl", "GET /snippets.json",
			"GET /me", "POST /me", "POST /me/bar", "GET /open", "POST /me/alerts", "POST /logout"},
		staff.Author: {"POST /posts/{id}/publish", "POST /posts/{id}/takedown", "POST /posts/{id}/schedule", "POST /posts/{id}/unschedule",
			"POST /posts/{id}/share", "POST /posts/{id}/unshare"},
		staff.Editor: {"POST /posts/bulk", "POST /posts/{id}/gift", "POST /posts/{id}/ungift", "GET /posts/{id}/email", "POST /posts/{id}/email",
			"GET /posts/{id}/email/view", "POST /posts/{id}/email/link", "GET /approvals", "GET /approvals/{id}", "POST /approvals/{id}",
			"GET /comments", "POST /comments/{id}", "GET /readers", "GET /social", "GET /social/{part}", "POST /social/notes",
			"POST /social/notes/{id}/remove", "POST /social/items/{id}", "POST /social/people", "POST /social/people/{id}", "GET /sites", "GET /snippets", "POST /snippets", "GET /files", "POST /files/{id}/remove", "GET /pictures", "POST /pictures/{name}/remove",
			"GET /activity", "POST /activity/{id}", "GET /conflicts", "GET /conflicts/{id}", "POST /conflicts/{id}",
			"GET /sources", "POST /sources/import", "POST /sources", "GET /sources/{id}", "POST /sources/{id}", "POST /sources/{id}/file"},
		staff.Owner: {"GET /posts/{id}/delete", "POST /posts/{id}/delete"},
	} {
		for _, p := range patterns {
			needed[p] = role
		}
	}
}

func needs(pattern string) staff.Role {
	if r, ok := needed[pattern]; ok {
		return r
	}
	return staff.Administrator
}

// desk is the answer to somebody signed in. It knows who that is, for the menu,
// and remembers how the request went, for the activity log.
type desk struct {
	http.ResponseWriter
	who    staff.Person
	status int
	detail string // what the log should say it was about
}

func (d *desk) WriteHeader(status int) {
	if d.status == 0 {
		d.status = status
	}
	d.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the connection.
func (d *desk) Unwrap() http.ResponseWriter { return d.ResponseWriter }

// about says what an action was done to, for the activity log.
func about(w http.ResponseWriter, what string) {
	if d, ok := w.(*desk); ok {
		d.detail = what
	}
}

func (s *server) team() staff.Store {
	return staff.Store{Pool: s.svc.Data.Pool, Workspace: s.ws.String()}
}

// session is who is signed in and may be here now. It is looked up every time, so
// taking somebody off the team works at once.
func (s *server) session(r *http.Request) (session, bool) {
	sess, ok := s.auth.session(r)
	if !ok || !s.enter(r.Context(), &sess) {
		return session{}, false
	}
	return sess, true
}

// enter fills in who the session belongs to. It is false if they may not come in.
func (s *server) enter(ctx context.Context, sess *session) bool {
	owner := s.auth.owner(sess.Email)
	sess.Who = staff.Person{Email: sess.Email, Role: staff.Owner}
	if s.svc.Data.Pool == nil {
		return owner
	}
	p, err := s.team().Enter(ctx, sess.Email, sess.Subject, owner)
	if err == nil {
		sess.Who = p
		return true
	}
	if !errors.Is(err, staff.ErrGone) {
		s.log.Error("staff not read", "err", err.Error())
	}
	return owner // whatever is wrong with the list, the owner can get in
}

// may answers with a refusal, and is false, if the role is too low or the post is
// somebody else's.
func (s *server) may(w http.ResponseWriter, r *http.Request, sess session) bool {
	refuse := func(msg string) bool {
		s.message(w, r, http.StatusForbidden, sess, "Not for your role", msg, r.PostForm.Get("body"))
		return false
	}
	if sess.Who.Role < needs(r.Pattern) {
		if needs(r.Pattern) == staff.Owner {
			return refuse("Only an owner of the blog can do that.")
		}
		return refuse("You are here as " + article(sess.Who.Role.String()) + ". An administrator can change that under Team.")
	}
	if sess.Who.Role >= staff.Editor || !strings.Contains(r.Pattern, " /posts/{id}") {
		return true
	}
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		return true // the page itself says there is no such post
	}
	head, err := s.head(r.Context(), id)
	if err != nil {
		s.fail(w, r, sess, err, r.PostForm.Get("body"))
		return false
	}
	if !mine(sess.Who, head.Document.Metadata.Authors) {
		return refuse("This post is somebody else's. You can open the ones you are an author of.")
	}
	return true
}

func article(noun string) string {
	if strings.ContainsAny(noun[:1], "aeio") {
		return "an " + noun
	}
	return "a " + noun
}

// mine reports whether a post by these authors is this person's to change.
func mine(who staff.Person, authors []string) bool {
	return who.Role >= staff.Editor || who.Slug != "" && slices.Contains(authors, who.Slug)
}

func (s *server) head(ctx context.Context, id identity.ID) (content.Revision, error) {
	asset, err := s.svc.Content.GetAsset(ctx, s.ws, id)
	if err != nil {
		return content.Revision{}, err
	}
	if asset.HeadRevisionID == nil {
		return content.Revision{}, content.ErrRevisionNotFound
	}
	return s.svc.Content.GetRevision(ctx, s.ws, id, *asset.HeadRevisionID)
}

// deeds are the actions the activity log keeps that nothing else records. Work on
// posts, publishing, sources and plugins is recorded where it happens.
var deeds = map[string]string{
	"GET /auth/callback":              "desk.signed_in",
	"GET /export.zip":                 "desk.exported",
	"GET /subscribers.csv":            "desk.subscribers_exported",
	"POST /import":                    "desk.imported",
	"POST /appearance":                "desk.appearance",
	"POST /appearance/site":           "desk.appearance",
	"POST /appearance/options":        "desk.appearance",
	"POST /appearance/effect":         "desk.appearance",
	"POST /themes":                    "desk.theme",
	"POST /themes/{slug}":             "desk.theme",
	"POST /themes/{slug}/remove":      "desk.theme_removed",
	"POST /collections":               "desk.collections",
	"POST /podcast":                   "desk.podcast",
	"POST /language":                  "desk.language",
	"POST /comments":                  "desk.comment_rules",
	"POST /comments/{id}":             "desk.comment",
	"POST /snippets":                  "desk.snippet",
	"POST /files/{id}/remove":         "desk.file_removed",
	"POST /pictures/{name}/remove":    "desk.picture_removed",
	"POST /readers/counting":          "desk.counting",
	"POST /posts/{id}/schedule":       "desk.scheduled",
	"POST /posts/{id}/unschedule":     "desk.unscheduled",
	"POST /posts/{id}/share":          "desk.shared",
	"POST /posts/{id}/unshare":        "desk.unshared",
	"POST /posts/{id}/gift":           "desk.gift",
	"POST /posts/{id}/ungift":         "desk.ungift",
	"POST /posts/{id}/email":          "desk.emailed",
	"POST /posts/{id}/email/link":     "desk.email_link",
	"POST /subscribers/{id}":          "desk.subscriber",
	"POST /subscribers/{id}/remove":   "desk.subscriber_removed",
	"POST /subscribers/{id}/look":     "desk.looked_as",
	"POST /subscribers/import":        "desk.subscribers_imported",
	"POST /subscribers/retry":         "desk.mail_retried",
	"POST /subscribers/mark":          "desk.subscribers_marked",
	"POST /subscribers/groups":        "desk.groups",
	"POST /subscribers/labels":        "desk.labels",
	"POST /newsletters":               "desk.newsletter",
	"POST /newsletters/settings":      "desk.sign_up_rules",
	"POST /newsletters/{id}":          "desk.newsletter",
	"POST /newsletters/{id}/remove":   "desk.newsletter_removed",
	"POST /automations":               "desk.automation",
	"POST /automations/{id}":          "desk.automation",
	"POST /automations/{id}/switch":   "desk.automation",
	"POST /automations/{id}/steps":    "desk.automation",
	"POST /automations/{id}/remove":   "desk.automation_removed",
	"POST /accounts":                  "desk.accounts",
	"POST /accounts/fields":           "desk.accounts",
	"POST /social/setup":              "desk.social",
	"POST /social/servers":            "desk.social_server",
	"POST /social/notes":              "desk.note",
	"POST /social/notes/{id}/remove":  "desk.note_removed",
	"POST /social/items/{id}":         "desk.social_item",
	"POST /social/people/{id}":        "desk.social_person",
	"POST /sites":                     "desk.sites",
	"POST /developers/keys":           "desk.key_made",
	"POST /developers/keys/{id}/stop": "desk.key_stopped",
	"POST /oauth/authorize":           "desk.app_let_in",
	"POST /assistants/{id}/stop":      "desk.app_stopped",
	"POST /team":                      "desk.invited",
	"POST /team/{id}":                 "desk.staff",
	"POST /team/{id}/remove":          "desk.staff_removed",
}

// note keeps an action for the activity log: who, what and when, never the text
// or a key. If that fails the action still happened, so it is only logged.
func (s *server) note(r *http.Request, sess session, detail string) {
	action, do := deeds[r.Pattern], r.PostForm.Get("do")
	if action == "" || s.svc.Data.Pool == nil || do == "preview" || do == "test" || do == "deny" {
		return
	}
	kind, id := "workspace", s.ws
	if strings.Contains(r.Pattern, " /posts/{id}") {
		if post, err := identity.Parse(r.PathValue("id")); err == nil {
			kind, id = "asset", post
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	act, _ := actor(sess)
	s.keepDeed(ctx, act.Type, act.ID, action, kind, id, detail)
}

func (s *server) keepDeed(ctx context.Context, actorType, by, action, kind string, id identity.ID, detail string) {
	meta, _ := json.Marshal(map[string]string{"detail": detail})
	if _, err := s.svc.Data.Pool.Exec(ctx, `INSERT INTO audit_events (id, workspace_id, actor_type, actor_id, action, resource_type, resource_id, request_id, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'admin',$8)`, newID().String(), s.ws.String(), actorType, by, action, kind, id.String(), meta); err != nil {
		s.log.Error("action not kept in the activity log", "action", action, "err", err.Error())
	}
}

var newID = identity.NewSystemGenerator().New
