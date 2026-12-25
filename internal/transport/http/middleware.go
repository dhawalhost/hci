package httptransport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/identity"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyPrincipal
)

func RequestIDFrom(ctx context.Context) string {
	s, _ := ctx.Value(keyRequestID).(string)
	return s
}

func principalFrom(ctx context.Context) auth.Principal {
	p, _ := ctx.Value(keyPrincipal).(auth.Principal)
	return p
}

var safeReqID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// requestID accepts a well-formed inbound X-Request-ID, otherwise mints one.
func requestID(ids *identity.Generator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Request-ID")
			if !safeReqID.MatchString(id) {
				id = "req_" + ids.New().String()
			}
			w.Header().Set("X-Request-ID", id)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyRequestID, id)))
		})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(c int) { s.status = c; s.ResponseWriter.WriteHeader(c) }

// accessLog logs method/path/status/duration. It never logs bodies or headers.
func accessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: 200}
			next.ServeHTTP(rec, r)
			log.InfoContext(r.Context(), "http request",
				"method", r.Method, "path", r.URL.Path, "status", rec.status,
				"duration_ms", time.Since(start).Milliseconds(), "request_id", RequestIDFrom(r.Context()))
		})
	}
}

func recoverer(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if p := recover(); p != nil {
					log.ErrorContext(r.Context(), "panic", "panic", p, "stack", string(debug.Stack()),
						"request_id", RequestIDFrom(r.Context()))
					writeError(w, r, log, newErr(500, "internal_error", "Internal error."))
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// authenticate resolves workspace + actor from credentials.
func authenticate(a auth.Authenticator, log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := a.Authenticate(r)
		if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
			writeError(w, r, log, err) // we could not look: that says nothing about the key
			return
		}
		if err != nil {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, r, log, newErr(401, "unauthenticated", "Valid bearer credentials are required."))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyPrincipal, p)))
	})
}

// agentRoutes is everything an agent may call, and the scope each needs. A
// route that is not listed is closed to agents, so new routes start closed.
var agentRoutes = map[string]string{
	"GET /v1/assets":                                  auth.ScopeRead,
	"GET /v1/assets/{assetID}":                        auth.ScopeRead,
	"GET /v1/assets/{assetID}/revisions":              auth.ScopeRead,
	"GET /v1/assets/{assetID}/revisions/{revisionID}": auth.ScopeRead,
	"GET /v1/assets/{assetID}/publications":           auth.ScopeRead,
	"GET /v1/destinations":                            auth.ScopeRead,
	"GET /v1/publications/{publicationID}":            auth.ScopeRead,
	"GET /v1/operations/{operationID}":                auth.ScopeRead,
	"GET /v1/publication-requests":                    auth.ScopeRead,
	"POST /v1/validate":                               auth.ScopeRead,
	"POST /v1/preview":                                auth.ScopeRead,
	"POST /v1/assets":                                 auth.ScopeDraft,
	"POST /v1/assets/{assetID}/revisions":             auth.ScopeDraft,
	"POST /v1/publication-requests":                   auth.ScopeRequestPublish,
	"GET /v1/posts/{postID}":                          auth.ScopeRead,
	"POST /v1/posts":                                  auth.ScopeDraft,
	"PATCH /v1/posts/{postID}":                        auth.ScopeDraft,
}

// keyRoutes is everything a key made in the editor may open, and the permission
// each needs. Routes that are not listed are closed to keys too. There is one way
// to publish, /posts/{id}/publish, because it checks what the editor checks.
var keyRoutes = map[string]string{
	"GET /v1/assets":                                  auth.ScopeRead,
	"GET /v1/assets/{assetID}":                        auth.ScopeRead,
	"GET /v1/assets/{assetID}/revisions":              auth.ScopeRead,
	"GET /v1/assets/{assetID}/revisions/{revisionID}": auth.ScopeRead,
	"GET /v1/assets/{assetID}/publications":           auth.ScopeRead,
	"GET /v1/assets/{assetID}/conflicts":              auth.ScopeRead,
	"GET /v1/destinations":                            auth.ScopeRead,
	"GET /v1/publications/{publicationID}":            auth.ScopeRead,
	"GET /v1/operations/{operationID}":                auth.ScopeRead,
	"GET /v1/publication-requests":                    auth.ScopeRead,
	"GET /v1/posts/{postID}":                          auth.ScopeRead,
	"POST /v1/validate":                               auth.ScopeRead,
	"POST /v1/preview":                                auth.ScopeRead,
	"POST /v1/assets":                                 auth.ScopeWrite,
	"POST /v1/assets/{assetID}/revisions":             auth.ScopeWrite,
	"POST /v1/posts":                                  auth.ScopeWrite,
	"PATCH /v1/posts/{postID}":                        auth.ScopeWrite,
	"POST /v1/publication-requests":                   auth.ScopeWrite,
	"POST /v1/posts/{postID}/publish":                 auth.ScopePublish,
	"POST /v1/posts/{postID}/unpublish":               auth.ScopePublish,
	"GET /v1/subscribers":                             auth.ScopeReaders,
	"POST /v1/subscribers":                            auth.ScopeReaders,
	"GET /v1/subscribers/{id}":                        auth.ScopeReaders,
	"PATCH /v1/subscribers/{id}":                      auth.ScopeReaders,
	"DELETE /v1/subscribers/{id}":                     auth.ScopeReaders,
	"GET /v1/labels":                                  auth.ScopeReaders,
	"GET /v1/newsletters":                             auth.ScopeReaders,
	"GET /v1/comments":                                auth.ScopeReaders,
	"PATCH /v1/comments/{id}":                         auth.ScopeReaders,
	"DELETE /v1/comments/{id}":                        auth.ScopeReaders,
	"GET /v1/settings":                                auth.ScopeSettings,
	"PATCH /v1/settings":                              auth.ScopeSettings,
	"GET /v1/webhooks":                                auth.ScopeWebhooks,
	"POST /v1/webhooks":                               auth.ScopeWebhooks,
	"DELETE /v1/webhooks/{id}":                        auth.ScopeWebhooks,
}

// anyScope are the routes every key and agent may open.
var anyScope = map[string]bool{"GET /v1/me": true}

// limit keeps agents and keys to what they were given.
func limit(log *slog.Logger, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := principalFrom(r.Context())
		_, pattern := mux.Handler(r)
		if anyScope[pattern] || !p.Key && p.Actor.Type != auth.ActorAgent {
			mux.ServeHTTP(w, r)
			return
		}
		if p.Key {
			if scope, ok := keyRoutes[pattern]; !ok || !p.Allows(scope) {
				why := "Keys cannot do that."
				if ok {
					why = "This key is not allowed to do that. It needs the permission \"" + scope + "\"."
				}
				writeError(w, r, log, newErr(403, "not_allowed_for_key", why))
				return
			}
		} else if scope, ok := agentRoutes[pattern]; !ok || !p.Allows(scope) {
			writeError(w, r, log, newErr(403, "not_allowed_for_agent", "This agent token does not allow that."))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func chain(h http.Handler, mws ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}
