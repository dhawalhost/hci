package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/media"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/publishing"
	"github.com/dhawalhost/hci/internal/staff"
)

func (s *server) teamRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /team", s.signedIn(s.showTeam))
	mux.HandleFunc("POST /team", s.signedIn(s.invite))
	mux.HandleFunc("GET /team/{id}", s.signedIn(s.showMember))
	mux.HandleFunc("POST /team/{id}", s.signedIn(s.saveMember))
	mux.HandleFunc("POST /team/{id}/remove", s.signedIn(s.removeMember))
	mux.HandleFunc("GET /me", s.signedIn(s.showMe))
	mux.HandleFunc("POST /me", s.signedIn(s.saveMe))
	mux.HandleFunc("POST /me/alerts", s.signedIn(s.saveAlerts))
	mux.HandleFunc("GET /log", s.signedIn(s.activityLog))
	mux.HandleFunc("POST /posts/{id}/ask", s.signedIn(s.ask))
	mux.HandleFunc("POST /posts/{id}/here", s.signedIn(s.here))
}

type roleInfo struct {
	Name, Does string
}

// roles are the ones an administrator can give.
var roles = []roleInfo{
	{"contributor", "Writes drafts and asks for them to be published"},
	{"author", "Writes and publishes their own posts"},
	{"editor", "Changes and publishes every post, sends it by email, answers comments"},
	{"administrator", "Everything, including subscribers, settings and this page"},
}

type teamPage struct {
	Here, Left []staff.Person
	Roles      []roleInfo
	One        *staff.Person
	Self       bool // the person looking at their own page
	Mail       bool // invitations and alerts can go out by email
	AuthorURL  string
	Bar        string // a link just made that shows the bar on the blog
}

func (s *server) teamView(sess session, title, msg string, t *teamPage) page {
	t.Roles, t.Mail = roles, s.svc.Newsletter != nil
	return page{Title: title, Email: sess.Email, CSRF: sess.CSRF, Section: "team", Message: msg, Team: t}
}

// staffProblem turns an error into words for whoever filled in the form.
func staffProblem(err error) string {
	var p staff.Problem
	switch {
	case errors.As(err, &p):
		return p.Error()
	case errors.Is(err, staff.ErrExists):
		return "That address is already on the team."
	case errors.Is(err, media.ErrType), errors.Is(err, media.ErrTooLarge):
		return strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
	}
	return ""
}

func (s *server) renderTeam(w http.ResponseWriter, r *http.Request, sess session, status int, msg string) {
	all, err := s.team().List(r.Context())
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	t := &teamPage{}
	for _, p := range all {
		if p.Removed != nil {
			t.Left = append(t.Left, p)
		} else {
			t.Here = append(t.Here, p)
		}
	}
	s.render(w, status, "team", s.teamView(sess, "Team", msg, t))
}

func (s *server) showTeam(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderTeam(w, r, sess, http.StatusOK, told(r, map[string]string{
		"invited": "Added. They can sign in now. Tell them the address of this editor.",
		"mailed":  "Added. An email with the address of this editor is on its way to them.",
		"removed": "Removed. They can no longer sign in."}))
}

func (s *server) invite(w http.ResponseWriter, r *http.Request, sess session) {
	p, err := s.team().Invite(r.Context(), r.PostForm.Get("email"), r.PostForm.Get("name"), staff.RoleOf(r.PostForm.Get("role")))
	if err != nil {
		if msg := staffProblem(err); msg != "" {
			s.renderTeam(w, r, sess, http.StatusUnprocessableEntity, "Not added: "+strings.ToLower(msg[:1])+msg[1:])
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	about(w, p.Name+" as "+p.Role.String())
	did := "invited"
	if s.svc.Newsletter != nil {
		did = "mailed"
		title := s.mailSite().Title
		text := sess.Who.Called() + " added you to " + title + " as " + article(p.Role.String()) + ".\n\nWrite here: " + s.auth.home() +
			"\n\nSign in with this address, " + p.Email + ".\n"
		if err := s.letters().Test(r.Context(), s.ws.String(), newsletter.Message{To: p.Email, Subject: "Write for " + title, Text: text}); err != nil {
			s.log.Warn("invitation not queued", "err", err.Error())
			did = "invited" // they are on the team all the same
		} else if s.svc.Wake != nil {
			s.svc.Wake()
		}
	}
	http.Redirect(w, r, "/team?did="+did, http.StatusSeeOther)
}

// member finds the person a page is about. ok is false once it has answered.
func (s *server) member(w http.ResponseWriter, r *http.Request, sess session) (staff.Person, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	p, err := s.team().Get(r.Context(), id)
	if errors.Is(err, staff.ErrGone) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such person.", "")
		return p, false
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return p, false
	}
	return p, true
}

func (s *server) renderMember(w http.ResponseWriter, sess session, status int, msg string, p staff.Person, bar ...string) {
	t := &teamPage{One: &p, Self: p.ID == sess.Who.ID, Bar: strings.Join(bar, "")}
	if p.Slug != "" && s.svc.BlogURL != "" {
		t.AuthorURL = strings.TrimRight(s.svc.BlogURL, "/") + "/authors/" + url.PathEscape(p.Slug)
	}
	s.render(w, status, "member", s.teamView(sess, p.Called(), msg, t))
}

func (s *server) showMember(w http.ResponseWriter, r *http.Request, sess session) {
	if p, ok := s.member(w, r, sess); ok {
		s.renderMember(w, sess, http.StatusOK, told(r, map[string]string{"saved": "Saved."}), p)
	}
}

// theirs says why somebody's page cannot be changed by whoever is looking.
func theirs(sess session, p staff.Person) string {
	switch {
	case p.Role == staff.Owner && p.ID != sess.Who.ID:
		return "Only the owner can change that."
	case p.Removed != nil:
		return "This person left. Add them again first."
	}
	return ""
}

func (s *server) saveMember(w http.ResponseWriter, r *http.Request, sess session) {
	p, ok := s.member(w, r, sess)
	if !ok {
		return
	}
	if msg := theirs(sess, p); msg != "" {
		s.renderMember(w, sess, http.StatusForbidden, msg, p)
		return
	}
	about(w, p.Called())
	// Nobody changes their own role, so there is always somebody above a mistake.
	if role := staff.RoleOf(r.PostForm.Get("role")); r.PostForm.Has("role") && p.ID != sess.Who.ID && role != p.Role {
		if err := s.team().SetRole(r.Context(), p.ID, role); err != nil {
			s.refuseMember(w, r, sess, err, p)
			return
		}
		about(w, p.Called()+", now "+role.String())
	}
	s.saveProfile(w, r, sess, p, "/team/"+strconv.FormatInt(p.ID, 10)+"?did=saved")
}

func (s *server) refuseMember(w http.ResponseWriter, r *http.Request, sess session, err error, p staff.Person) {
	if msg := staffProblem(err); msg != "" {
		s.renderMember(w, sess, http.StatusUnprocessableEntity, "Not saved. "+msg, p)
		return
	}
	s.fail(w, r, sess, err, "")
}

func (s *server) saveProfile(w http.ResponseWriter, r *http.Request, sess session, p staff.Person, to string) {
	p.Name, p.Bio, p.Website = r.PostForm.Get("name"), strings.ReplaceAll(r.PostForm.Get("bio"), "\r\n", "\n"), r.PostForm.Get("website")
	var err error
	if s.svc.Media != nil {
		p.Picture, err = s.picture(r, "picture", p.Picture)
	}
	if err == nil {
		err = s.team().SaveProfile(r.Context(), p)
	}
	if err != nil {
		s.refuseMember(w, r, sess, err, p)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *server) removeMember(w http.ResponseWriter, r *http.Request, sess session) {
	p, ok := s.member(w, r, sess)
	if !ok {
		return
	}
	msg := theirs(sess, p)
	if p.ID == sess.Who.ID {
		msg = "You cannot remove yourself."
	}
	if msg != "" {
		s.renderMember(w, sess, http.StatusForbidden, msg, p)
		return
	}
	about(w, p.Called())
	if err := s.team().Remove(r.Context(), p.ID); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/team?did=removed", http.StatusSeeOther)
}

func (s *server) showMe(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderMember(w, sess, http.StatusOK, told(r, map[string]string{"saved": "Saved."}), sess.Who)
}

func (s *server) saveMe(w http.ResponseWriter, r *http.Request, sess session) {
	s.saveProfile(w, r, sess, sess.Who, "/me?did=saved")
}

func (s *server) saveAlerts(w http.ResponseWriter, r *http.Request, sess session) {
	on := func(k string) bool { return r.PostForm.Get(k) != "" }
	if err := s.team().SaveAlerts(r.Context(), sess.Who.ID, staff.Alerts{Comments: on("comments"), SignUps: on("sign_ups"),
		Requests: on("requests"), Answers: on("answers")}); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	http.Redirect(w, r, "/me?did=saved", http.StatusSeeOther)
}

// ---- posts ------------------------------------------------------------------

type writer struct {
	Slug, Name string
	On         bool
}

// writers fills in who the editor offers as authors of a post: those it has, in
// their order, then the rest of the team. Somebody working alone is not asked.
func (s *server) writers(ctx context.Context, e *editorPage) error {
	if s.svc.Data.Pool == nil {
		return nil
	}
	all, err := s.team().List(ctx)
	if err != nil {
		return err
	}
	e.Writers = nil
	for _, slug := range e.Form.Authors {
		name := slug
		if i := slices.IndexFunc(all, func(p staff.Person) bool { return p.Slug == slug }); i >= 0 {
			name = all[i].Name
		}
		e.Writers = append(e.Writers, writer{slug, name, true})
	}
	for _, p := range all {
		if p.Slug != "" && p.Removed == nil && !slices.Contains(e.Form.Authors, p.Slug) {
			e.Writers = append(e.Writers, writer{p.Slug, p.Name, false})
		}
	}
	return nil
}

// authorsOf decides whose a post is once saved. Below editor nobody can change it.
func authorsOf(r *http.Request, sess session, was []string) []string {
	if sess.Who.Role < staff.Editor || r.PostForm.Get("written") == "" {
		return was
	}
	return r.PostForm["author"]
}

// first is whose a new post is until somebody says otherwise. The owner's posts
// stay in the blog's own name.
func first(sess session) []string {
	if sess.Who.Role < staff.Owner && sess.Who.Slug != "" {
		return []string{sess.Who.Slug}
	}
	return nil
}

// ask leaves a request to publish for an editor to decide.
func (s *server) ask(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := s.pathPost(w, r, sess)
	if !ok {
		return
	}
	asset, head, e, err := s.load(r.Context(), id, identity.ID{})
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	refuse := func(msg string) { s.show(w, sess, http.StatusConflict, asset.Title, msg, e) }
	if r.PostForm.Get("base") != head.ID.String() {
		refuse("The post changed after you opened this page. Check the text, then ask.")
		return
	}
	var chosen []target
	for _, t := range e.Targets {
		if slices.Contains(r.PostForm["destination"], t.ID.String()) {
			chosen = append(chosen, t)
		}
	}
	if len(chosen) == 0 {
		refuse("Choose where it should be published.")
		return
	}
	_, act := actor(sess)
	for _, t := range chosen {
		if _, err := s.svc.Publishing.RequestPublication(r.Context(), publishing.RequestCommand{WorkspaceID: s.ws, Actor: act, RequestID: "admin",
			AssetID: id, RevisionID: head.ID, DestinationID: t.ID, Note: strings.TrimSpace(r.PostForm.Get("note"))}); err != nil {
			if errors.Is(err, publishing.ErrRequestStale) {
				refuse("The post changed a moment ago. Reload the page, then ask.")
				return
			}
			if msg := explain(err); msg != "" {
				refuse(msg)
				return
			}
			s.fail(w, r, sess, err, "")
			return
		}
	}
	http.Redirect(w, r, "/posts/"+id.String()+"?asked=1", http.StatusSeeOther)
}

// asked is how the latest request for each place stands.
func (s *server) asked(ctx context.Context, id identity.ID) ([]approvalRow, error) {
	all, err := s.svc.Publishing.ListRequests(ctx, s.ws, id)
	if err != nil {
		return nil, err
	}
	names, _, err := s.destinationLabels(ctx)
	if err != nil {
		return nil, err
	}
	latest := map[identity.ID]publishing.Request{}
	for _, v := range all {
		if old, ok := latest[v.DestinationID]; !ok || v.CreatedAt.After(old.CreatedAt) {
			latest[v.DestinationID] = v
		}
	}
	var out []approvalRow
	for _, v := range latest {
		out = append(out, approvalRow{Destination: names[v.DestinationID], Status: v.Status, Created: v.CreatedAt})
	}
	slices.SortFunc(out, func(a, b approvalRow) int { return strings.Compare(a.Destination, b.Destination) })
	return out, nil
}

// called names whoever did something, from what the records keep of them.
func (s *server) called(ctx context.Context) (func(id string) string, error) {
	names := map[string]string{}
	if s.svc.Data.Pool != nil {
		rows, err := s.svc.Data.Pool.Query(ctx, `SELECT 'oidc:' || subject, COALESCE(NULLIF(name,''), email) FROM staff WHERE workspace_id=$1 AND subject<>''`, s.ws.String())
		if err != nil {
			return nil, err
		}
		var id, name string
		if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error { names[id] = name; return nil }); err != nil {
			return nil, err
		}
	}
	return func(id string) string {
		if n := names[id]; n != "" {
			return n
		}
		return id
	}, nil
}

// here is asked by an open post every little while. It answers who else has the
// post open, and whether somebody saved a newer version.
func (s *server) here(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := identity.Parse(r.PathValue("id"))
	var others []string
	newer := false
	if err == nil {
		var head string
		if others, err = s.team().Here(r.Context(), id.String(), sess.Who.ID); err == nil {
			err = s.svc.Data.Pool.QueryRow(r.Context(), `SELECT COALESCE(head_revision_id,'') FROM content_assets WHERE workspace_id=$1 AND id=$2`,
				s.ws.String(), id.String()).Scan(&head)
			newer = head != r.PostForm.Get("base")
		}
	}
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"others": others, "newer": newer})
}

// ---- activity log -------------------------------------------------------------

type logRow struct {
	ID, Who, Action, Did, Asset, Title, Detail string
	At                                         time.Time
	Lost                                       bool // its post was deleted since
}

type logPage struct {
	Rows   []logRow
	Staff  []staff.Person
	Who    int64
	Older  string // address of the page before
	Newest bool
}

// did says in words what each kept action was. Others are not shown.
var did = map[string]string{
	"asset.created": "started", "asset.erased": "deleted a post for good", "revision.created": "saved a version of", "revision.merged": "merged two versions of",
	"conflict.resolved": "settled a conflict in", "conflict.dismissed": "dismissed a conflict in",
	"source.registered": "connected a source to", "source.authority_changed": "changed a source of", "source.write_grant_changed": "changed a source of",
	"source.location_changed": "moved a source of", "publication.operation_enqueued": "published", "publication.requested": "asked to publish",
	"publication.request_approved": "approved", "publication.request_rejected": "did not approve",
	"destination.registered": "connected a place to publish", "destination.key_changed": "changed the key of a connection",
	"plugin.installed": "installed a plugin", "plugin.approved": "approved a plugin", "plugin.enabled": "turned a plugin on", "plugin.disabled": "turned a plugin off",
	"plugin.removed": "removed a plugin", "plugin.secret_rotated": "made a new signing secret for a plugin",
	"desk.signed_in": "signed in", "desk.exported": "downloaded the whole blog", "desk.subscribers_exported": "downloaded the list of subscribers",
	"desk.imported": "imported posts", "desk.appearance": "changed how the blog looks", "desk.comment_rules": "changed who can comment",
	"desk.key_made": "made the API key", "desk.key_stopped": "stopped the API key", "desk.app_let_in": "let in the AI app", "desk.app_stopped": "stopped the AI app",
	"desk.comment": "answered or moderated a comment", "desk.snippet": "changed a snippet", "desk.file_removed": "removed a file", "desk.picture_removed": "deleted a picture", "desk.counting": "changed the counting of readers",
	"desk.scheduled": "set a time for", "desk.unscheduled": "cancelled the time of", "desk.shared": "made a private link to", "desk.unshared": "stopped the private link to",
	"desk.gift": "made a gift link to", "desk.ungift": "stopped the gift link to", "desk.emailed": "emailed", "desk.email_link": "changed a link in the email of",
	"desk.subscriber": "changed a subscriber", "desk.subscriber_removed": "deleted a subscriber", "desk.looked_as": "looked at the blog as a subscriber",
	"desk.subscribers_imported": "imported subscribers", "desk.subscribers_marked": "changed several subscribers", "desk.mail_retried": "tried sending emails again", "desk.groups": "changed a saved group", "desk.labels": "changed a label",
	"desk.newsletter": "changed a newsletter", "desk.newsletter_removed": "removed a newsletter", "desk.sign_up_rules": "changed the sign-up settings",
	"desk.automation": "changed an automation", "desk.automation_removed": "removed an automation", "desk.accounts": "changed the settings of accounts",
	"desk.social": "changed the blog’s account on the social web", "desk.social_server": "changed the blocked servers", "desk.note": "wrote a note on the social web",
	"desk.note_removed": "deleted a note on the social web", "desk.social_item": "answered, liked or shared on the social web", "desk.social_person": "changed whom the blog follows:",
	"desk.sites": "changed the recommended sites", "desk.theme": "changed the theme", "desk.theme_removed": "removed the theme", "desk.collections": "changed the collections or the home page",
	"desk.podcast": "changed the podcast", "desk.language": "changed the words of the blog, in",
	"desk.invited": "added", "desk.staff": "changed", "desk.staff_removed": "removed",
}

const logLength = 100

// Log reads what people and assistants did, newest first. The programs' own
// steps are left out.
func (q Queries) Log(ctx context.Context, ws identity.ID, who int64, before string) ([]logRow, error) {
	actions := make([]string, 0, len(did))
	for a := range did {
		actions = append(actions, a)
	}
	rows, err := q.Pool.Query(ctx, `
		SELECT e.id, COALESCE(NULLIF(p.name,''), p.email, e.actor_id), e.action, COALESCE(a.id::text,''), COALESCE(`+titleOf+`,''), COALESCE(e.metadata->>'detail',''), e.created_at, COALESCE(e.metadata->>'type',''),
			a.id IS NULL AND e.action<>'asset.erased' AND e.resource_type IN ('asset','revision','publication','publication_request','conflict','source')
		FROM (SELECT * FROM audit_events e WHERE e.workspace_id=$1 AND ($2='' OR e.id < $2) AND e.actor_type<>'system' AND e.action = ANY($3)
				AND e.metadata->>'type' IS DISTINCT FROM 'reconcile'
				AND NOT (e.action='revision.created' AND e.metadata->>'sequence'='1')
				AND ($4=0 OR e.actor_id = (SELECT 'oidc:' || subject FROM staff WHERE workspace_id=$1 AND id=$4 AND subject<>''))
			ORDER BY e.id DESC LIMIT $5) e
		LEFT JOIN staff p ON p.workspace_id=e.workspace_id AND p.subject<>'' AND e.actor_id='oidc:' || p.subject
		LEFT JOIN content_assets a ON a.workspace_id=e.workspace_id AND a.id = COALESCE(CASE e.resource_type
			WHEN 'asset' THEN e.resource_id
			WHEN 'revision' THEN (SELECT asset_id FROM content_revisions x WHERE x.id=e.resource_id)
			WHEN 'publication' THEN (SELECT asset_id FROM publications x WHERE x.id=e.resource_id)
			WHEN 'publication_request' THEN (SELECT asset_id FROM publication_requests x WHERE x.id=e.resource_id)
			WHEN 'conflict' THEN (SELECT asset_id FROM content_conflicts x WHERE x.id=e.resource_id)
			WHEN 'source' THEN (SELECT asset_id FROM content_sources x WHERE x.id=e.resource_id) END)
		ORDER BY e.id DESC`, ws.String(), before, actions, who, logLength)
	return collect(rows, err, func(r pgx.Rows, v *logRow) error {
		var kind string
		err := r.Scan(&v.ID, &v.Who, &v.Action, &v.Asset, &v.Title, &v.Detail, &v.At, &kind, &v.Lost)
		v.Did = did[v.Action]
		if v.Action == "publication.operation_enqueued" && kind == string(publishing.OpDelete) {
			v.Did = "took down"
		}
		return err
	})
}

func (s *server) activityLog(w http.ResponseWriter, r *http.Request, sess session) {
	q := r.URL.Query()
	who, _ := strconv.ParseInt(q.Get("who"), 10, 64)
	before := q.Get("before")
	if _, err := identity.Parse(before); err != nil {
		before = ""
	}
	l := &logPage{Who: who, Newest: before == ""}
	var err1, err2 error
	l.Rows, err1 = s.svc.Data.Log(r.Context(), s.ws, who, before)
	l.Staff, err2 = s.team().List(r.Context())
	if err := errors.Join(err1, err2); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	if len(l.Rows) == logLength {
		l.Older = "/log?" + url.Values{"who": {strconv.FormatInt(who, 10)}, "before": {l.Rows[logLength-1].ID}}.Encode()
	}
	s.render(w, http.StatusOK, "log", page{Title: "Activity log", Email: sess.Email, CSRF: sess.CSRF, Section: "activity", Log: l})
}
