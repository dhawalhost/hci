package httptransport

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/blog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/plugins"
)

// Site is what the editor lends the API: the same reads and writes its own pages
// use, so both keep the same rules.
type Site interface {
	Comments(ctx context.Context, ws identity.ID) ([]Comment, error)
	// AnswerComment shows a comment, with a reply that may be empty.
	AnswerComment(ctx context.Context, ws identity.ID, id int64, reply string) error
	DeleteComment(ctx context.Context, ws identity.ID, id int64) error
	Settings(ctx context.Context, ws identity.ID) (blog.Settings, error)
	// SaveSettings publishes them. problem says what is wrong with them, for the caller.
	SaveSettings(ctx context.Context, ws identity.ID, v blog.Settings) (problem string, err error)
	// Closed says why this may not go public yet, or nothing.
	Closed(ctx context.Context, doc content.CanonicalDocument) (string, error)
	// Did keeps an action in the activity log.
	Did(ctx context.Context, ws identity.ID, actorType, actor, action, detail string)
}

// did records what this request changed, for the actions nothing else records.
func (s *server) did(r *http.Request, action, detail string) {
	p := principalFrom(r.Context())
	s.Site.Did(r.Context(), p.WorkspaceID, p.Actor.Type, p.Actor.ID, action, detail)
}

// GET /v1/me: who the key is and what it may do. Tools use it to test a key.
func (s *server) me(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	scopes := p.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"actor": actorDTO{p.Actor.Type, p.Actor.ID}, "permissions": scopes,
		"workspace_id": p.WorkspaceID.String(), "request_id": RequestIDFrom(r.Context())})
}

// Comment is one reader's comment.
type Comment struct {
	ID           int64     `json:"id"`
	PostTitle    string    `json:"post_title"`
	PostSlug     string    `json:"post_slug"`
	Name         string    `json:"name"`
	Body         string    `json:"body"`
	Reply        string    `json:"reply"`
	Approved     bool      `json:"approved"`
	Pinned       bool      `json:"pinned"`
	SubscriberID int64     `json:"subscriber_id,omitempty"` // left out: not signed in
	Likes        int       `json:"likes"`
	Reports      int       `json:"reports"`
	CreatedAt    time.Time `json:"created_at"`
}

// findComment gives the comment a path names.
func (s *server) findComment(r *http.Request) (Comment, error) {
	id, err := numberIn(r)
	if err != nil {
		return Comment{}, err
	}
	all, err := s.Site.Comments(r.Context(), principalFrom(r.Context()).WorkspaceID)
	if err != nil {
		return Comment{}, err
	}
	for _, c := range all {
		if c.ID == id {
			return c, nil
		}
	}
	return Comment{}, newErr(404, "comment_not_found", "Comment not found.")
}

// GET /v1/comments[?approved=false]: those waiting first, then the newest, up to 600.
func (s *server) listComments(w http.ResponseWriter, r *http.Request) {
	all, err := s.Site.Comments(r.Context(), principalFrom(r.Context()).WorkspaceID)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	only := r.URL.Query().Get("approved")
	items := []Comment{}
	for _, c := range all {
		if only == "" || (only == "true") == c.Approved {
			items = append(items, c)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}

// PATCH /v1/comments/{id}: approve it, answer it, or both.
func (s *server) changeComment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Approved *bool   `json:"approved"`
		Reply    *string `json:"reply"`
	}
	err := decodeBody(w, r, s.MaxBodyBytes, &req)
	switch {
	case err != nil:
	case req.Approved != nil && !*req.Approved:
		err = newErr(422, "validation_failed", "approved: a comment that was shown cannot go back to waiting. Delete it instead.")
	case req.Approved == nil && req.Reply == nil:
		err = newErr(422, "validation_failed", "Send approved, reply or both.")
	case req.Reply != nil && utf8.RuneCountInString(*req.Reply) > 2000:
		err = newErr(422, "validation_failed", "reply: at most 2,000 characters.")
	}
	var c Comment
	if err == nil {
		c, err = s.findComment(r)
	}
	if err == nil {
		if req.Reply != nil {
			c.Reply = strings.TrimSpace(strings.ReplaceAll(*req.Reply, "\r\n", "\n"))
		}
		c.Approved = true // an answer nobody can see would be no answer
		err = s.Site.AnswerComment(r.Context(), principalFrom(r.Context()).WorkspaceID, c.ID, c.Reply)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.did(r, "desk.comment", "")
	writeJSON(w, http.StatusOK, map[string]any{"comment": c, "request_id": RequestIDFrom(r.Context())})
}

// DELETE /v1/comments/{id}
func (s *server) deleteComment(w http.ResponseWriter, r *http.Request) {
	c, err := s.findComment(r)
	if err == nil {
		err = s.Site.DeleteComment(r.Context(), principalFrom(r.Context()).WorkspaceID, c.ID)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.did(r, "desk.comment", "")
	w.WriteHeader(http.StatusNoContent)
}

// settingsDTO adds what blog.Settings keeps apart.
type settingsDTO struct {
	*blog.Settings
	Redirects *[]blog.Redirect `json:"redirects"`
}

func (s *server) writeSettings(w http.ResponseWriter, r *http.Request, v blog.Settings) {
	if v.Redirects == nil {
		v.Redirects = []blog.Redirect{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": settingsDTO{&v, &v.Redirects}, "request_id": RequestIDFrom(r.Context())})
}

// patch gives v with the names the body has replaced whole. Decoding over v
// itself would mix the old and new entries of lists and maps.
func (s *server) patch(w http.ResponseWriter, r *http.Request, v blog.Settings) (blog.Settings, error) {
	var next blog.Settings
	var sent map[string]json.RawMessage
	if err := decodeBody(w, r, s.MaxBodyBytes, &sent); err != nil {
		return next, err
	}
	now, err := json.Marshal(settingsDTO{&v, &v.Redirects})
	if err != nil {
		return next, err
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(now, &all); err != nil {
		return next, err
	}
	maps.Copy(all, sent)
	whole, err := json.Marshal(all)
	if err != nil {
		return next, err
	}
	dec := json.NewDecoder(bytes.NewReader(whole))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&settingsDTO{&next, &next.Redirects}); err != nil {
		return next, newErr(422, "validation_failed", "That is not a setting, or not the right kind of value: "+strings.TrimPrefix(err.Error(), "json: "))
	}
	return next, nil
}

// GET /v1/settings
func (s *server) getSettings(w http.ResponseWriter, r *http.Request) {
	v, err := s.Site.Settings(r.Context(), principalFrom(r.Context()).WorkspaceID)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.writeSettings(w, r, v)
}

// PATCH /v1/settings: the names that are sent are replaced, the others stay.
func (s *server) changeSettings(w http.ResponseWriter, r *http.Request) {
	ws := principalFrom(r.Context()).WorkspaceID
	v, err := s.Site.Settings(r.Context(), ws)
	if err == nil {
		v, err = s.patch(w, r, v)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	problem, err := s.Site.SaveSettings(r.Context(), ws, v)
	if err == nil && problem != "" {
		err = newErr(422, "validation_failed", problem)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.did(r, "desk.appearance", "")
	s.writeSettings(w, r, v)
}

type webhookDTO struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Events    []string  `json:"events"`
	Status    string    `json:"status"`
	Secret    string    `json:"secret,omitempty"` // only in the answer that made it
	CreatedAt time.Time `json:"created_at"`
}

func toWebhookDTO(p plugins.Plugin) webhookDTO {
	d := webhookDTO{ID: p.ID.String(), Name: p.Name, Events: []string{}, Status: string(p.Status), CreatedAt: p.CreatedAt}
	if m, err := plugins.ParseManifest(p.Manifest); err == nil {
		d.Name, d.Events = m.Description, m.Events
	}
	return d
}

// GET /v1/webhooks. The addresses are left out: they often hold a secret.
func (s *server) listWebhooks(w http.ResponseWriter, r *http.Request) {
	all, err := s.Webhooks.Webhooks(r.Context(), principalFrom(r.Context()).WorkspaceID)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]webhookDTO, 0, len(all))
	for _, p := range all {
		items = append(items, toWebhookDTO(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "events": plugins.Events(), "request_id": RequestIDFrom(r.Context())})
}

// POST /v1/webhooks
func (s *server) addWebhook(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	var req struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if req.Name == "" {
		req.Name = strings.TrimPrefix(p.Actor.ID, "key ")
	}
	got, secret, err := s.Webhooks.AddWebhook(r.Context(), p.WorkspaceID, plugins.Actor{Type: p.Actor.Type, ID: p.Actor.ID},
		plugins.Webhook{Label: req.Name, URL: req.URL, Events: req.Events, Quiet: true})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	d := toWebhookDTO(got)
	d.Secret = secret
	writeJSON(w, http.StatusCreated, map[string]any{"webhook": d, "request_id": RequestIDFrom(r.Context())})
}

// DELETE /v1/webhooks/{id}
func (s *server) removeWebhook(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "id")
	if err == nil {
		err = s.Webhooks.RemoveWebhook(r.Context(), p.WorkspaceID, plugins.Actor{Type: p.Actor.Type, ID: p.Actor.ID}, id)
	}
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
