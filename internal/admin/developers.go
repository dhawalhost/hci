// The Developers page: keys for programs, webhooks, and the API itself.
package admin

import (
	"context"
	"errors"
	"net/http"

	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
	httptransport "github.com/dhawalhost/hci/internal/transport/http"
)

type developersPage struct {
	Keys, Stopped []auth.Key
	Scopes        []choice
	Key           auth.Key // the form, handed back
	Secret        string   // a new key or signing secret, shown this once
	SecretOf      string   // "key" or "webhook"

	Webhooks    []pluginRow
	Events      []choice
	Hook        plugins.Webhook // the form, handed back
	CanWebhooks bool
	API         string // where the editor's API is
}

// choice is one box to tick.
type choice struct {
	Name, Words string
	On          bool
}

// What each permission of a key allows, in the owner's words.
var keyWords = map[string]string{
	auth.ScopeRead:     "Read posts, drafts too",
	auth.ScopeWrite:    "Save drafts and ask to publish them",
	auth.ScopePublish:  "Publish posts and take them down",
	auth.ScopeReaders:  "Read and change subscribers and comments",
	auth.ScopeSettings: "Read and change how the blog is set up",
	auth.ScopeWebhooks: "Add and remove webhooks",
}

func choices(names []string, words map[string]string, on []string) []choice {
	out := make([]choice, 0, len(names))
	for _, n := range names {
		c := choice{Name: n, Words: words[n]}
		for _, o := range on {
			c.On = c.On || o == n
		}
		out = append(out, c)
	}
	return out
}

var keyIDs = identity.NewSystemGenerator()

func (s *server) keys() auth.Keys { return auth.Keys{Pool: s.svc.Data.Pool, IDs: keyIDs} }

func (s *server) developerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /developers", s.signedIn(func(w http.ResponseWriter, r *http.Request, sess session) {
		s.showDevelopers(w, r, sess, http.StatusOK, told(r, map[string]string{"stopped": "The key no longer works."}),
			&developersPage{Key: auth.Key{Scopes: []string{auth.ScopeRead}}, Hook: plugins.Webhook{Events: []string{"publication.published"}}})
	}))
	mux.HandleFunc("POST /developers/keys", s.signedIn(s.makeKey))
	mux.HandleFunc("POST /developers/keys/{id}/stop", s.signedIn(s.stopKey))
	mux.HandleFunc("POST /developers/webhooks", s.signedIn(s.addWebhook))

	// The API answers here too, so a key works at the address people know. It is
	// signed in to by key alone: a browser session opens nothing.
	mux.Handle("/api/", http.StripPrefix("/api", s.api("/api", s.keys())))
}

// api is the API under prefix, for whoever who lets in.
func (s *server) api(prefix string, who auth.Authenticator) http.Handler {
	api := httptransport.NewHandler(httptransport.Deps{
		Log: s.log, Content: s.svc.Content, Publishing: s.svc.Publishing, Auth: who, DB: pinger{s}, IDs: keyIDs, MaxBodyBytes: 4 << 20,
		Prefix: prefix, Readers: s.svc.Newsletter, Site: siteAPI{s}, Webhooks: s.svc.Plugins,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r)
		if r.Method != http.MethodGet {
			s.wake()
		}
	})
}

func (s *server) showDevelopers(w http.ResponseWriter, r *http.Request, sess session, status int, msg string, p *developersPage) {
	all, err := s.keys().List(r.Context(), s.ws)
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	for _, k := range all {
		if k.Revoked == nil {
			p.Keys = append(p.Keys, k)
		} else {
			p.Stopped = append(p.Stopped, k)
		}
	}
	p.Scopes, p.Events = choices(auth.KeyScopes, keyWords, p.Key.Scopes), choices(plugins.Events(), eventWords, p.Hook.Events)
	p.API = s.base.String() + "/api/v1"
	if s.svc.Plugins != nil {
		p.CanWebhooks = s.svc.Plugins.Secrets != nil
		hooks, err := s.svc.Plugins.Webhooks(r.Context(), s.ws)
		if err != nil {
			s.fail(w, r, sess, err, "")
			return
		}
		for _, h := range hooks {
			p.Webhooks = append(p.Webhooks, s.pluginRow(h))
		}
	}
	s.render(w, status, "developers", page{Title: "Developers", Email: sess.Email, CSRF: sess.CSRF, Section: "developers", Message: msg, Developers: p})
}

func (s *server) makeKey(w http.ResponseWriter, r *http.Request, sess session) {
	want := auth.Key{Name: r.PostForm.Get("name"), Assistant: r.PostForm.Get("for") == "assistant", Scopes: r.PostForm["scope"]}
	secret, err := s.keys().Make(r.Context(), s.ws, sess.Email, want)
	p := &developersPage{Key: want, Hook: plugins.Webhook{Events: []string{"publication.published"}}}
	var wrong *auth.ErrKey
	if errors.As(err, &wrong) {
		s.showDevelopers(w, r, sess, http.StatusUnprocessableEntity, "No key was made. "+wrong.Why, p)
		return
	}
	if err != nil {
		s.fail(w, r, sess, err, "")
		return
	}
	about(w, want.Name)
	p.Key, p.Secret, p.SecretOf = auth.Key{Scopes: []string{auth.ScopeRead}}, secret, "key"
	s.showDevelopers(w, r, sess, http.StatusOK, "", p)
}

func (s *server) stopKey(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := identity.Parse(r.PathValue("id"))
	if err != nil {
		s.message(w, r, http.StatusNotFound, sess, "Not found", "There is no such key.", "")
		return
	}
	name, err := s.keys().Stop(r.Context(), s.ws, id)
	about(w, name)
	s.done(w, r, sess, err, "/developers?did=stopped")
}

func (s *server) addWebhook(w http.ResponseWriter, r *http.Request, sess session) {
	if !s.pluginsAvailable(w, r, sess) {
		return
	}
	p := &developersPage{Key: auth.Key{Scopes: []string{auth.ScopeRead}},
		Hook: plugins.Webhook{Label: r.PostForm.Get("name"), URL: r.PostForm.Get("url"), Events: r.PostForm["event"]}}
	_, secret, err := s.svc.Plugins.AddWebhook(r.Context(), s.ws, s.pluginActor(sess), p.Hook)
	if err != nil {
		msg, ok := explainPlugin(err)
		if !ok {
			s.log.Warn("webhook not added", "err", err.Error())
			msg = "That address could not be reached. Check that it is public and uses https."
		}
		s.showDevelopers(w, r, sess, http.StatusUnprocessableEntity, msg, p)
		return
	}
	p.Hook, p.Secret, p.SecretOf = plugins.Webhook{Events: []string{"publication.published"}}, secret, "webhook"
	s.showDevelopers(w, r, sess, http.StatusOK, "", p)
}

type pinger struct{ s *server }

func (p pinger) Ping(ctx context.Context) error {
	if p.s.svc.Ping == nil {
		return nil
	}
	return p.s.svc.Ping(ctx)
}

// siteAPI lends the API what the editor's own pages use.
type siteAPI struct{ s *server }

func (a siteAPI) Comments(ctx context.Context, ws identity.ID) ([]httptransport.Comment, error) {
	all, err := a.s.svc.Data.Comments(ctx, ws)
	out := make([]httptransport.Comment, 0, len(all))
	for _, c := range all {
		out = append(out, httptransport.Comment{ID: c.ID, PostTitle: c.Title, PostSlug: c.Slug, Name: c.Name, Body: c.Body, Reply: c.Reply,
			Approved: c.Approved, Pinned: c.Pinned, SubscriberID: c.Person, Likes: c.Likes, Reports: c.Reports, CreatedAt: c.At})
	}
	return out, err
}

func (a siteAPI) AnswerComment(ctx context.Context, ws identity.ID, id int64, reply string) error {
	return a.s.svc.Data.AnswerComment(ctx, ws, id, reply)
}

func (a siteAPI) DeleteComment(ctx context.Context, ws identity.ID, id int64) error {
	return a.s.svc.Data.DeleteComment(ctx, ws, id)
}

func (a siteAPI) Settings(ctx context.Context, ws identity.ID) (blog.Settings, error) {
	return a.s.svc.Data.SiteSettings(ctx, ws)
}

func (a siteAPI) SaveSettings(ctx context.Context, ws identity.ID, v blog.Settings) (string, error) {
	problem, err := a.s.svc.Data.siteProblem(ctx, ws, v)
	if err != nil || problem != "" {
		return problem, err
	}
	return "", a.s.svc.Data.SetSiteSettings(ctx, ws, v)
}

func (a siteAPI) Closed(ctx context.Context, doc content.CanonicalDocument) (string, error) {
	closed, err := a.s.closed(ctx, doc)
	if err != nil || !closed {
		return "", err
	}
	return accountsFirst, nil
}

func (a siteAPI) Did(ctx context.Context, ws identity.ID, actorType, actor, action, detail string) {
	a.s.keepDeed(context.WithoutCancel(ctx), actorType, actor, action, "workspace", ws, detail)
}
