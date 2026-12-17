package httptransport

import (
	"net/http"
	"strings"
	"time"

	"github.com/dhawalhost/hci/internal/adapters/ownedblog"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/publishing"
)

// GET /v1/assets
func (s *server) listAssets(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	limit, err := queryLimit(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	assets, err := s.Content.ListAssets(r.Context(), p.WorkspaceID, limit)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]assetDTO, 0, len(assets))
	for _, a := range assets {
		items = append(items, toAssetDTO(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}

type checkDTO struct {
	Valid     bool                   `json:"valid"`
	Problem   string                 `json:"problem,omitempty"`
	Title     string                 `json:"title,omitempty"`
	Words     int                    `json:"words"`
	Warnings  []content.ParseWarning `json:"warnings"`
	HTML      string                 `json:"html,omitempty"`
	RequestID string                 `json:"request_id"`
}

// check reads Markdown without saving anything.
func (s *server) check(w http.ResponseWriter, r *http.Request, html bool) {
	var req struct {
		Markdown string `json:"markdown"`
	}
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	out := checkDTO{Warnings: []content.ParseWarning{}, RequestID: RequestIDFrom(r.Context())}
	parsed, err := content.ParseMarkdown([]byte(req.Markdown), s.Content.Limits)
	if err == nil {
		err = content.ValidateDocument(parsed.Document, s.Content.Limits)
	}
	if err != nil {
		out.Problem = err.Error()
	} else {
		out.Valid, out.Title = true, parsed.Document.Metadata.Title
		out.Words = len(strings.Fields(req.Markdown))
		out.Warnings = append(out.Warnings, parsed.Warnings...)
		if html {
			out.HTML = ownedblog.Render(parsed.Document)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /v1/validate
func (s *server) validate(w http.ResponseWriter, r *http.Request) { s.check(w, r, false) }

// POST /v1/preview
func (s *server) preview(w http.ResponseWriter, r *http.Request) { s.check(w, r, true) }

type requestDTO struct {
	ID            string     `json:"id"`
	AssetID       string     `json:"asset_id"`
	RevisionID    string     `json:"revision_id"`
	DestinationID string     `json:"destination_id"`
	Status        string     `json:"status"`
	Note          string     `json:"note"`
	RequestedBy   actorDTO   `json:"requested_by"`
	DecidedAt     *time.Time `json:"decided_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

func toRequestDTO(v publishing.Request) requestDTO {
	return requestDTO{ID: v.ID.String(), AssetID: v.AssetID.String(), RevisionID: v.RevisionID.String(),
		DestinationID: v.DestinationID.String(), Status: string(v.Status), Note: v.Note,
		RequestedBy: actorDTO{v.RequestedBy.Type, v.RequestedBy.ID}, DecidedAt: v.DecidedAt, CreatedAt: v.CreatedAt}
}

// GET /v1/publication-requests[?asset_id=]
func (s *server) listRequests(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	var asset identity.ID
	if v := r.URL.Query().Get("asset_id"); v != "" {
		id, err := parseID(v, "asset_id")
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		asset = id
	}
	all, err := s.Publishing.ListRequests(r.Context(), p.WorkspaceID, asset)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]requestDTO, 0, len(all))
	for _, v := range all {
		items = append(items, toRequestDTO(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}

// POST /v1/publication-requests. There is deliberately no route to approve one.
func (s *server) createRequest(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	var req struct {
		AssetID       string `json:"asset_id"`
		RevisionID    string `json:"revision_id"`
		DestinationID string `json:"destination_id"`
		Note          string `json:"note"`
	}
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := publishing.RequestCommand{WorkspaceID: p.WorkspaceID, Actor: pubActor(p), RequestID: RequestIDFrom(r.Context()), Note: req.Note}
	for _, f := range []struct {
		dst        *identity.ID
		name, text string
	}{{&cmd.AssetID, "asset_id", req.AssetID}, {&cmd.RevisionID, "revision_id", req.RevisionID}, {&cmd.DestinationID, "destination_id", req.DestinationID}} {
		id, err := parseID(f.text, f.name)
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		*f.dst = id
	}
	v, err := s.Publishing.RequestPublication(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"publication_request": toRequestDTO(v), "request_id": RequestIDFrom(r.Context())})
}
