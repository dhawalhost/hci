// Package httptransport is the REST adapter: it translates HTTP to service
// calls and domain errors to the stable error envelope. No business rules live here.
package httptransport

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
)

type Pinger interface {
	Ping(ctx context.Context) error
}

type Deps struct {
	Log          *slog.Logger
	Content      *content.Service
	Publishing   *publishing.Service
	Auth         auth.Authenticator
	DB           Pinger
	IDs          *identity.Generator
	MaxBodyBytes int64
	Prefix       string // the path this is served under, such as "/api"; for Location

	// What only the editor's own server offers. Without them their routes do not exist.
	Readers  *newsletter.List
	Site     Site
	Webhooks *plugins.Service
}

type server struct {
	Deps
}

// NewHandler wires routes and middleware.
func NewHandler(d Deps) http.Handler {
	s := &server{d}
	api := http.NewServeMux()
	api.HandleFunc("GET /v1/assets", s.listAssets)
	api.HandleFunc("POST /v1/assets", s.createAsset)
	api.HandleFunc("POST /v1/validate", s.validate)
	api.HandleFunc("POST /v1/preview", s.preview)
	api.HandleFunc("GET /v1/publication-requests", s.listRequests)
	api.HandleFunc("POST /v1/publication-requests", s.createRequest)
	api.HandleFunc("GET /v1/assets/{assetID}", s.getAsset)
	api.HandleFunc("GET /v1/assets/{assetID}/revisions", s.listRevisions)
	api.HandleFunc("GET /v1/assets/{assetID}/revisions/{revisionID}", s.getRevision)
	api.HandleFunc("POST /v1/assets/{assetID}/revisions", s.proposeRevision)
	api.HandleFunc("POST /v1/assets/{assetID}/merges", s.createMerge)
	api.HandleFunc("GET /v1/assets/{assetID}/sources", s.listSources)
	api.HandleFunc("POST /v1/assets/{assetID}/sources", s.registerSource)
	api.HandleFunc("GET /v1/sources/{sourceID}", s.getSource)
	api.HandleFunc("PATCH /v1/sources/{sourceID}", s.updateSource)
	api.HandleFunc("POST /v1/sources/{sourceID}/ingestions", s.ingestSnapshot)
	api.HandleFunc("GET /v1/sources/{sourceID}/observations", s.listObservations)
	api.HandleFunc("POST /v1/imports", s.importSnapshot)
	api.HandleFunc("POST /v1/destinations", s.registerDestination)
	api.HandleFunc("GET /v1/destinations", s.listDestinations)
	api.HandleFunc("GET /v1/assets/{assetID}/publications", s.listPublications)
	api.HandleFunc("POST /v1/assets/{assetID}/publications", s.createPublication)
	api.HandleFunc("GET /v1/publications/{publicationID}", s.getPublication)
	api.HandleFunc("POST /v1/publications/{publicationID}/operations", s.enqueueOperation)
	api.HandleFunc("GET /v1/operations/{operationID}", s.getOperation)
	api.HandleFunc("GET /v1/assets/{assetID}/conflicts", s.listConflicts)
	api.HandleFunc("POST /v1/conflicts/{conflictID}/resolutions", s.resolveConflict)

	api.HandleFunc("GET /v1/me", s.me)
	api.HandleFunc("POST /v1/posts", s.createPost)
	api.HandleFunc("GET /v1/posts/{postID}", s.getPost)
	api.HandleFunc("PATCH /v1/posts/{postID}", s.changePost)
	api.HandleFunc("POST /v1/posts/{postID}/publish", s.deliverPost(false))
	api.HandleFunc("POST /v1/posts/{postID}/unpublish", s.deliverPost(true))
	if d.Readers != nil && d.Site != nil {
		api.HandleFunc("GET /v1/subscribers", s.listSubscribers)
		api.HandleFunc("POST /v1/subscribers", s.addSubscriber)
		api.HandleFunc("GET /v1/subscribers/{id}", s.getSubscriber)
		api.HandleFunc("PATCH /v1/subscribers/{id}", s.changeSubscriber)
		api.HandleFunc("DELETE /v1/subscribers/{id}", s.deleteSubscriber)
		api.HandleFunc("GET /v1/labels", s.listLabels)
		api.HandleFunc("GET /v1/newsletters", s.listNewsletters)
	}
	if d.Site != nil {
		api.HandleFunc("GET /v1/comments", s.listComments)
		api.HandleFunc("PATCH /v1/comments/{id}", s.changeComment)
		api.HandleFunc("DELETE /v1/comments/{id}", s.deleteComment)
		api.HandleFunc("GET /v1/settings", s.getSettings)
		api.HandleFunc("PATCH /v1/settings", s.changeSettings)
	}
	if d.Webhooks != nil {
		api.HandleFunc("GET /v1/webhooks", s.listWebhooks)
		api.HandleFunc("POST /v1/webhooks", s.addWebhook)
		api.HandleFunc("DELETE /v1/webhooks/{id}", s.removeWebhook)
	}

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	root.HandleFunc("GET /readyz", s.ready)
	root.Handle("/v1/", authenticate(d.Auth, d.Log, limit(d.Log, api)))
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, d.Log, newErr(404, "not_found", "No such route."))
	})
	return chain(root, requestID(d.IDs), recoverer(d.Log), accessLog(d.Log))
}

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.DB.Ping(ctx); err != nil {
		s.Log.WarnContext(r.Context(), "readiness failed", "err", err)
		writeJSON(w, 503, map[string]string{"status": "unavailable"})
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ready"})
}
