// The plugins page: install a plugin, say what it may do, watch what it receives.
package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
)

// DeliveryRow is one event sent to a plugin.
type DeliveryRow struct {
	Event, Status, Error string
	Attempts             int
	HTTPStatus           int
	Created              time.Time
}

// DeliveryReport says what has happened to a plugin's events.
type DeliveryReport struct {
	Pending, Delivered, Failed, Cancelled int
	Recent                                []DeliveryRow
}

// PluginDeliveries reads a plugin's recent deliveries and their totals.
func (q Queries) PluginDeliveries(ctx context.Context, ws, plugin identity.ID) (DeliveryReport, error) {
	var r DeliveryReport
	err := q.Pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE status='pending'), count(*) FILTER (WHERE status='delivered'),
		count(*) FILTER (WHERE status='failed'), count(*) FILTER (WHERE status='cancelled')
		FROM webhook_deliveries WHERE workspace_id=$1 AND plugin_id=$2`, ws.String(), plugin.String()).
		Scan(&r.Pending, &r.Delivered, &r.Failed, &r.Cancelled)
	if err != nil {
		return r, err
	}
	rows, err := q.Pool.Query(ctx, `SELECT event, status, last_error, attempts, COALESCE(last_status, 0), created_at
		FROM webhook_deliveries WHERE workspace_id=$1 AND plugin_id=$2 ORDER BY created_at DESC, id DESC LIMIT 10`,
		ws.String(), plugin.String())
	r.Recent, err = collect(rows, err, func(rows pgx.Rows, d *DeliveryRow) error {
		return rows.Scan(&d.Event, &d.Status, &d.Error, &d.Attempts, &d.HTTPStatus, &d.Created)
	})
	return r, err
}

// What each scope lets a plugin do, in the owner's words.
var scopeWords = map[string]string{
	"read":            "Read your posts and what is published where",
	"draft":           "Save drafts for you to review",
	"request_publish": "Ask you to publish a post (you still decide)",
}

// What each event means, in the owner's words.
var eventWords = map[string]string{
	"revision.created":        "a new version of a post is saved",
	"post.scheduled":          "a post gets a time to go out",
	"post.unscheduled":        "a post loses its time to go out",
	"publication.requested":   "someone asks to publish a post",
	"publication.approved":    "a request to publish is approved",
	"publication.rejected":    "a request to publish is turned down",
	"publication.published":   "a post goes live",
	"publication.failed":      "publishing a post fails",
	"publication.unpublished": "a post is taken down",
	"publication.out_of_sync": "a copy was changed at its destination",
	"conflict.opened":         "two versions of a post clash",
	"conflict.closed":         "a clash is settled",
	"subscriber.confirmed":    "a reader confirms a subscription",
	"subscriber.left":         "a reader unsubscribes",
	"subscriber.deleted":      "a subscriber is deleted",
	"subscriber.labelled":     "a subscriber gets a label",
	"subscriber.unlabelled":   "a subscriber loses a label",
	"member.joined":           "a reader makes an account",
	"comment.created":         "a reader leaves a comment",
	"comment.approved":        "a comment is approved",
	"comment.deleted":         "a comment is deleted",
	"newsletter.started":      "a post starts going out by email",
	"file.added":              "a file is uploaded",
	"site.changed":            "the settings of the blog change",
	"staff.joined":            "somebody joins the team",
}

// eventsInWords reads events as a sentence: "a post goes live, or publishing fails".
func eventsInWords(ev []string) string {
	var w []string
	for _, e := range ev {
		if x, ok := eventWords[e]; ok {
			w = append(w, x)
		}
	}
	switch len(w) {
	case 0:
		return ""
	case 1:
		return w[0]
	}
	return strings.Join(w[:len(w)-1], ", ") + ", or " + w[len(w)-1]
}

type pluginRow struct {
	ID, Name, Version, Description string
	Status, State                  string // State: the words the owner reads
	Gives                          []string
	Bundled                        bool
}

// bundledCard is a plugin that ships with HCI and is not installed yet.
type bundledCard struct {
	Name, Title, Summary, Detail string
	When                         string
	Suggested                    bool
	Fields                       []bundledField
}

// bundledField is one setting to fill in. Secrets are typed into a hidden box.
type bundledField struct {
	Name, Label, Placeholder, Help, Input string
	Optional                              bool
}

func fieldsOf(b plugins.Builtin) []bundledField {
	var out []bundledField
	for _, st := range b.Asked() {
		in := "text"
		switch st.Type {
		case plugins.TypeURL:
			in = "url"
		case plugins.TypeEmail:
			in = "email"
		case plugins.TypeSecret:
			in = "password"
		}
		out = append(out, bundledField{Name: st.Name, Label: st.Label, Placeholder: st.Placeholder, Help: st.Help, Input: in, Optional: st.Optional})
	}
	return out
}

type pluginsPage struct {
	Items   []pluginRow
	Bundled []bundledCard
	Ready   bool // the server can keep signing secrets
}

type pluginPage struct {
	Plugin      pluginRow
	Address     string
	Asks        []string // what it asks for, in words
	Events      []string
	Kind        string // the destination kind it provides, if any
	Destination []string
	CanAdd      bool
	Pending     bool // waiting for approval
	Report      DeliveryReport
	Secret      string // shown once, right after install or a new secret
	Bundled     bool   // ships with HCI: no server, no signing secret
	Detail      string
	When        string
	Webhook     bool
}

func gives(m plugins.Manifest) []string {
	var out []string
	if m.Destination != nil {
		out = append(out, "Publishes posts to its own destination")
	}
	if len(m.Events) > 0 {
		out = append(out, "Hears about "+join(m.Events))
	}
	return out
}

func join(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ", "
		}
		out += v
	}
	return out
}

var stateWords = map[plugins.Status]string{
	plugins.StatusPending:  "Waiting for your approval",
	plugins.StatusEnabled:  "On",
	plugins.StatusDisabled: "Off",
}

func (s *server) pluginRow(p plugins.Plugin) pluginRow {
	row := pluginRow{ID: p.ID.String(), Name: p.Name, Version: p.Version, Status: string(p.Status), State: stateWords[p.Status]}
	if m, err := plugins.ParseManifest(p.Manifest); err == nil {
		row.Description, row.Gives = m.Description, gives(m)
	}
	if b, ok := plugins.BuiltinOf(p); ok {
		row.Name, row.Bundled = b.Title, true
		if plugins.IsWebhook(p) && p.Name != b.Name { // an older one has no name of its own
			row.Name, row.Description = row.Description, ""
		}
	}
	return row
}

func (s *server) pluginsAvailable(w http.ResponseWriter, r *http.Request, sess session) bool {
	if s.svc.Plugins == nil {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "Plugins are not set up on this server.", "")
		return false
	}
	return true
}

func (s *server) showPlugins(w http.ResponseWriter, r *http.Request, sess session, status int, msg string) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	list, err := s.svc.Plugins.List(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	pp := &pluginsPage{Ready: s.svc.Plugins.Secrets != nil}
	have := map[string]bool{}
	for _, p := range list {
		if plugins.IsWebhook(p) {
			continue // on the Developers page
		}
		pp.Items = append(pp.Items, s.pluginRow(p))
		have[p.Name] = true
	}
	for _, b := range plugins.Builtins() {
		if !have[b.Name] && b.Name != "webhook" {
			pp.Bundled = append(pp.Bundled, bundledCard{Name: b.Name, Title: b.Title, Summary: b.Summary, Detail: b.Detail,
				Fields: fieldsOf(b), When: eventsInWords(b.Events), Suggested: b.Suggested})
		}
	}
	s.render(w, status, "plugins", page{Title: "Plugins", Section: "plugins", Email: sess.Email, CSRF: sess.CSRF, Message: msg,
		Text: r.PostForm.Get("address"), Plugins: pp, Open: r.PostForm.Get("bundled")})
}

func (s *server) plugins(w http.ResponseWriter, r *http.Request, sess session) {
	s.showPlugins(w, r, sess, http.StatusOK, "")
}

func (s *server) pluginID(w http.ResponseWriter, r *http.Request, sess session) (identity.ID, bool) {
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such plugin.", "")
		return id, false
	}
	return id, true
}

// showPlugin draws one plugin. secret is set only on the page that follows
// install or a new secret: it is not kept anywhere HCI can read it back.
func (s *server) showPlugin(w http.ResponseWriter, r *http.Request, sess session, id identity.ID, status int, msg, secret string) {
	ctx := r.Context()
	p, err := s.svc.Plugins.Get(ctx, s.ws, id)
	if errors.Is(err, plugins.ErrNotFound) {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such plugin.", "")
		return
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	pg := &pluginPage{Plugin: s.pluginRow(p), Address: p.BaseURL, Kind: p.DestinationKind, Secret: secret,
		Pending: p.Status == plugins.StatusPending}
	if b, ok := plugins.BuiltinOf(p); ok {
		pg.Bundled, pg.Detail, pg.Address = true, b.Detail, ""
		pg.When, pg.Webhook = eventsInWords(b.Events), plugins.IsWebhook(p)
	}
	for _, sc := range p.RequestedScopes {
		pg.Asks = append(pg.Asks, scopeWords[sc])
	}
	if m, err := plugins.ParseManifest(p.Manifest); err == nil {
		pg.Events = m.Events
		if pg.Webhook {
			pg.When = eventsInWords(m.Events)
		}
	}
	if p.DestinationKind != "" {
		dests, err := s.svc.Publishing.ListDestinations(ctx, s.ws)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		for _, d := range dests {
			if d.Kind == p.DestinationKind {
				pg.Destination = append(pg.Destination, d.AccountID)
			}
		}
		pg.CanAdd = p.Status == plugins.StatusEnabled
	}
	if pg.Report, err = s.svc.Data.PluginDeliveries(ctx, s.ws, id); err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	s.render(w, status, "plugin", page{Title: pg.Plugin.Name, Section: "plugins", Email: sess.Email, CSRF: sess.CSRF, Message: msg, Plugin: pg})
}

func (s *server) plugin(w http.ResponseWriter, r *http.Request, sess session) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	if id, ok := s.pluginID(w, r, sess); ok {
		s.showPlugin(w, r, sess, id, http.StatusOK, "", "")
	}
}

// explainPlugin says in words why a plugin action was refused. ok is false for
// errors that are the server's, which are logged and shown generally.
func explainPlugin(err error) (string, bool) {
	switch {
	case errors.Is(err, plugins.ErrManifest):
		return "The plugin's manifest was not accepted. " + err.Error() + ".", true
	case errors.Is(err, plugins.ErrBaseURLInvalid):
		return "That address is not valid. Use the https:// address of the plugin, without a query or a login.", true
	case errors.Is(err, plugins.ErrBlockedAddress):
		return "That address is not on the public internet, so it is not allowed.", true
	case errors.Is(err, plugins.ErrExists):
		return "A plugin with that name or destination is already installed.", true
	case errors.Is(err, plugins.ErrBuiltinRefused):
		return "The test did not go through, so nothing was added. Check what you entered. " + err.Error() + ".", true
	case errors.Is(err, plugins.ErrSettings):
		return "Fill in every box. " + err.Error() + ".", true
	case errors.Is(err, plugins.ErrNoKeys):
		return "This plugin is not available on this server.", true
	case errors.Is(err, plugins.ErrNotBundled):
		return "There is no bundled plugin with that name.", true
	case errors.Is(err, plugins.ErrBuiltinAction):
		return "A bundled plugin is part of HCI. It has no manifest or signing secret to renew.", true
	case errors.Is(err, plugins.ErrNoSecrets):
		return "Set HCI_SECRETS_KEY on the server first: the plugin's signing secret needs somewhere to be kept.", true
	case errors.Is(err, plugins.ErrInUse):
		return "Posts are published through this plugin, and those destinations cannot be deleted. Turn the plugin off instead.", true
	case errors.Is(err, plugins.ErrNeedsApproval), errors.Is(err, plugins.ErrScopeNotAsked):
		return "Approve what the plugin asks for first.", true
	case errors.Is(err, plugins.ErrNameChanged):
		return "The address now belongs to a different plugin. Install that one separately.", true
	case errors.Is(err, plugins.ErrKindChanged):
		return "The plugin changed the destination it provides. Remove it and install it again.", true
	case errors.Is(err, plugins.ErrNotFound):
		return "There is no such plugin.", true
	case errors.Is(err, plugins.ErrResponseTooLarge):
		return "The plugin's manifest is too large.", true
	}
	return "", false
}

func (s *server) pluginActor(sess session) plugins.Actor {
	_, act := actor(sess)
	return plugins.Actor{Type: act.Type, ID: act.ID}
}

func (s *server) installPlugin(w http.ResponseWriter, r *http.Request, sess session) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	p, secret, err := s.svc.Plugins.Install(r.Context(), s.ws, s.pluginActor(sess), r.PostForm.Get("address"))
	if err != nil {
		if msg, ok := explainPlugin(err); ok {
			s.showPlugins(w, r, sess, http.StatusUnprocessableEntity, msg)
			return
		}
		s.log.Warn("plugin install failed", "err", err.Error())
		s.showPlugins(w, r, sess, http.StatusUnprocessableEntity, "The plugin could not be read from that address. Check that it is public, uses https and publishes /.well-known/hci-plugin.json.")
		return
	}
	s.showPlugin(w, r, sess, p.ID, http.StatusOK, "Installed. It does nothing until you approve it.", secret)
}

// installBundled adds a plugin that ships with HCI. The address it is given is
// tested first; nothing is stored if the test message is refused.
func (s *server) installBundled(w http.ResponseWriter, r *http.Request, sess session) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	name := r.PathValue("name")
	values := map[string]string{}
	if b, ok := plugins.LookupBuiltin(name); ok {
		for _, st := range b.Asked() {
			values[st.Name] = r.PostForm.Get(st.Name)
		}
	}
	p, err := s.svc.Plugins.InstallBundled(r.Context(), s.ws, s.pluginActor(sess), name, values)
	if err != nil {
		if msg, ok := explainPlugin(err); ok {
			r.PostForm.Set("bundled", name)
			s.showPlugins(w, r, sess, http.StatusUnprocessableEntity, msg)
			return
		}
		s.log.Warn("bundled plugin install failed", "plugin", name, "err", err.Error())
		r.PostForm.Set("bundled", name)
		s.showPlugins(w, r, sess, http.StatusUnprocessableEntity, "That address could not be reached. Check that it is public and uses https.")
		return
	}
	s.showPlugin(w, r, sess, p.ID, http.StatusOK, "Added and on. A test message was sent to your address.", "")
}

// change runs one change to a plugin and shows the plugin afterwards.
func (s *server) change(done string, do func(ctx context.Context, id identity.ID, who plugins.Actor, r *http.Request) (secret string, err error)) handler {
	return func(w http.ResponseWriter, r *http.Request, sess session) {
		if !s.pluginsAvailable(w, r, sess) {
			return
		}
		id, ok := s.pluginID(w, r, sess)
		if !ok {
			return
		}
		secret, err := do(r.Context(), id, s.pluginActor(sess), r)
		if err != nil {
			if msg, ok := explainPlugin(err); ok {
				s.showPlugin(w, r, sess, id, http.StatusUnprocessableEntity, msg, "")
				return
			}
			s.fail(w, r, sess, err, "")
			return
		}
		s.showPlugin(w, r, sess, id, http.StatusOK, done, secret)
	}
}

func (s *server) pluginRoutes(mux *http.ServeMux) {
	svc := s.svc.Plugins
	mux.HandleFunc("GET /plugins", s.signedIn(s.plugins))
	mux.HandleFunc("POST /plugins", s.signedIn(s.installPlugin))
	mux.HandleFunc("POST /plugins-bundled/{name}", s.signedIn(s.installBundled))
	mux.HandleFunc("GET /plugins/{id}", s.signedIn(s.plugin))
	mux.HandleFunc("POST /plugins/{id}/approve", s.signedIn(s.change("Approved. The plugin is on.",
		func(ctx context.Context, id identity.ID, who plugins.Actor, _ *http.Request) (string, error) {
			p, err := svc.Get(ctx, s.ws, id)
			if err != nil {
				return "", err
			}
			_, err = svc.Approve(ctx, s.ws, who, id, p.RequestedScopes)
			return "", err
		})))
	mux.HandleFunc("POST /plugins/{id}/on", s.signedIn(s.change("The plugin is on.",
		func(ctx context.Context, id identity.ID, who plugins.Actor, _ *http.Request) (string, error) {
			_, err := svc.SetEnabled(ctx, s.ws, who, id, true)
			return "", err
		})))
	mux.HandleFunc("POST /plugins/{id}/off", s.signedIn(s.change("The plugin is off. Events that happen meanwhile are not sent later.",
		func(ctx context.Context, id identity.ID, who plugins.Actor, _ *http.Request) (string, error) {
			_, err := svc.SetEnabled(ctx, s.ws, who, id, false)
			return "", err
		})))
	mux.HandleFunc("POST /plugins/{id}/refresh", s.signedIn(s.change("Read the manifest again.",
		func(ctx context.Context, id identity.ID, who plugins.Actor, _ *http.Request) (string, error) {
			p, err := svc.Refresh(ctx, s.ws, who, id)
			if err == nil && p.Status == plugins.StatusPending {
				return "", nil
			}
			return "", err
		})))
	mux.HandleFunc("POST /plugins/{id}/secret", s.signedIn(s.change("New signing secret. The old one stopped working.",
		func(ctx context.Context, id identity.ID, who plugins.Actor, _ *http.Request) (string, error) {
			return svc.RotateSecret(ctx, s.ws, who, id)
		})))
	mux.HandleFunc("POST /plugins/{id}/destination", s.signedIn(s.addPluginDestination))
	mux.HandleFunc("POST /plugins/{id}/remove", s.signedIn(s.removePlugin))
}

func (s *server) addPluginDestination(w http.ResponseWriter, r *http.Request, sess session) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	id, ok := s.pluginID(w, r, sess)
	if !ok {
		return
	}
	p, err := s.svc.Plugins.Get(r.Context(), s.ws, id)
	if err != nil {
		if msg, ok := explainPlugin(err); ok {
			s.showPlugins(w, r, sess, http.StatusNotFound, msg)
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	account := r.PostForm.Get("account")
	if p.Status != plugins.StatusEnabled || p.DestinationKind == "" || account == "" {
		s.showPlugin(w, r, sess, id, http.StatusUnprocessableEntity, "Turn the plugin on and give the account or site name it should publish to.", "")
		return
	}
	_, act := actor(sess)
	if _, err := s.svc.Publishing.RegisterDestination(r.Context(), publishing.RegisterDestinationCommand{WorkspaceID: s.ws, Actor: act,
		RequestID: request, Kind: p.DestinationKind, AccountID: account}); err != nil {
		msg := "That destination could not be added. " + explain(err)
		if errors.Is(err, publishing.ErrDestinationExists) {
			msg = "That account is already a destination."
		}
		s.showPlugin(w, r, sess, id, http.StatusUnprocessableEntity, msg, "")
		return
	}
	s.showPlugin(w, r, sess, id, http.StatusOK, "Added. Choose it when you publish a post.", "")
}

func (s *server) removePlugin(w http.ResponseWriter, r *http.Request, sess session) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	id, ok := s.pluginID(w, r, sess)
	if !ok {
		return
	}
	if r.PostForm.Get("sure") != "yes" {
		s.showPlugin(w, r, sess, id, http.StatusUnprocessableEntity, "Tick the box to confirm that you want to remove it.", "")
		return
	}
	if err := s.svc.Plugins.Remove(r.Context(), s.ws, s.pluginActor(sess), id); err != nil {
		if msg, ok := explainPlugin(err); ok {
			s.showPlugin(w, r, sess, id, http.StatusUnprocessableEntity, msg, "")
			return
		}
		s.fail(w, r, sess, err, "")
		return
	}
	s.showPlugins(w, r, sess, http.StatusOK, "Removed. Its signing secret is deleted.")
}
