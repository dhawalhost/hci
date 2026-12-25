package httptransport

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/dhawalhost/hci/internal/content"
)

type observationDTO struct {
	ID            string          `json:"id"`
	SourceID      string          `json:"source_id"`
	AssetID       string          `json:"asset_id"`
	ObservedToken string          `json:"observed_token"`
	SourceHash    string          `json:"source_hash"`
	Location      *string         `json:"location"`
	ParseStatus   string          `json:"parse_status"`
	Outcome       string          `json:"outcome"`
	RevisionID    *string         `json:"revision_id"`
	ParserVersion int             `json:"parser_version"`
	ObservedAt    time.Time       `json:"observed_at"`
	ReceivedAt    time.Time       `json:"received_at"`
	Details       json.RawMessage `json:"details"`
}

func toObservationDTO(o content.Observation) observationDTO {
	d := observationDTO{ID: o.ID.String(), SourceID: o.SourceID.String(), AssetID: o.AssetID.String(), ObservedToken: o.Token,
		SourceHash: o.SourceHash, ParseStatus: o.ParseStatus, Outcome: string(o.Outcome), RevisionID: idPtr(o.RevisionID),
		ParserVersion: o.ParserVersion, ObservedAt: o.ObservedAt, ReceivedAt: o.ReceivedAt, Details: o.Details}
	if o.Location != "" {
		d.Location = &o.Location
	}
	if len(d.Details) == 0 {
		d.Details = json.RawMessage(`{}`)
	}
	return d
}

type ingestResponse struct {
	Source         sourceDTO              `json:"source"`
	Asset          assetDTO               `json:"asset"`
	Observation    observationDTO         `json:"observation"`
	Result         string                 `json:"result"`
	RevisionResult string                 `json:"revision_result,omitempty"`
	Revision       *revisionDTO           `json:"revision"`
	Conflict       *conflictDTO           `json:"conflict"`
	RenamedFrom    *string                `json:"renamed_from"`
	Warnings       []content.ParseWarning `json:"warnings"`
	RequestID      string                 `json:"request_id"`
}

type snapshotBody struct {
	ObservedToken string    `json:"observed_token"`
	ObservedAt    time.Time `json:"observed_at"`
	Location      string    `json:"location"`
	Content       *string   `json:"content"`
	ContentBase64 *string   `json:"content_base64"`
}

func (b snapshotBody) bytes() ([]byte, error) {
	switch {
	case b.Content != nil && b.ContentBase64 != nil:
		return nil, &content.ValidationError{Code: "validation_failed", Field: "content", Reason: "give content or content_base64, not both"}
	case b.Content != nil:
		return []byte(*b.Content), nil
	case b.ContentBase64 != nil:
		raw, err := base64.StdEncoding.DecodeString(*b.ContentBase64)
		if err != nil {
			return nil, &content.ValidationError{Code: "validation_failed", Field: "content_base64", Reason: "not valid base64"}
		}
		return raw, nil
	}
	return nil, &content.ValidationError{Code: "validation_failed", Field: "content", Reason: "required"}
}

func (s *server) writeIngestResult(w http.ResponseWriter, r *http.Request, res content.IngestResult) {
	rid := RequestIDFrom(r.Context())
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	switch res.Outcome {
	case content.ObsUnparseable:
		writeJSON(w, http.StatusUnprocessableEntity, errorBody{Error: errorInner{Code: "snapshot_unparseable",
			Message: "The snapshot could not be parsed. It was preserved as an observation and is not mergeable.",
			Details: map[string]any{"observation_id": res.Observation.ID.String(), "source_id": res.Source.ID.String(),
				"details": json.RawMessage(res.Observation.Details)}}, RequestID: rid})
		return
	case content.ObsStale:
		writeJSON(w, http.StatusConflict, errorBody{Error: errorInner{Code: "stale_observation",
			Message: "A newer observation was already recorded for this source; this one changed nothing.",
			Details: map[string]any{"observation_id": res.Observation.ID.String(), "source_id": res.Source.ID.String(),
				"last_observed_token": res.Source.LastObservedToken}}, RequestID: rid})
		return
	}
	w.Header().Set("ETag", res.Asset.ETag())
	out := ingestResponse{Source: toSourceDTO(res.Source), Asset: toAssetDTO(res.Asset), Observation: toObservationDTO(res.Observation),
		Result: string(res.Outcome), RevisionResult: string(res.RevisionOutcome), RenamedFrom: res.RenamedFrom,
		Warnings: res.Warnings, RequestID: rid}
	if out.Warnings == nil {
		out.Warnings = []content.ParseWarning{}
	}
	if res.Revision != nil {
		rv := toRevisionDTO(*res.Revision)
		out.Revision = &rv
	}
	if res.Conflict != nil {
		c := toConflictDTO(*res.Conflict)
		out.Conflict = &c
	}
	writeJSON(w, res.IngestStatus(), out)
}

// POST /v1/sources/{sourceID}/ingestions
func (s *server) ingestSnapshot(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	sid, err := pathID(r, "sourceID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	key, err := idempotencyKey(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req snapshotBody
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	raw, err := req.bytes()
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	res, err := s.Content.IngestSnapshot(r.Context(), content.IngestCommand{WorkspaceID: p.WorkspaceID, Actor: p.Actor,
		RequestID: RequestIDFrom(r.Context()), IdempotencyKey: key, SourceID: sid, ObservedToken: req.ObservedToken,
		ObservedAt: req.ObservedAt, Location: req.Location, Content: raw})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.writeIngestResult(w, r, res)
}

type importRequest struct {
	snapshotBody
	Provider         string  `json:"provider"`
	ExternalAccount  string  `json:"external_account"`
	ExternalID       string  `json:"external_id"`
	Title            string  `json:"title"`
	ContentType      string  `json:"content_type"`
	Authority        string  `json:"authority"`
	WriteEnabled     bool    `json:"write_enabled"`
	ReplacesSourceID *string `json:"replaces_source_id"`
	ForceNew         bool    `json:"force_new"`
}

// POST /v1/imports
func (s *server) importSnapshot(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	key, err := idempotencyKey(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req importRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	raw, err := req.bytes()
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := content.ImportCommand{WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()),
		IdempotencyKey: key, Provider: req.Provider, ExternalAccount: req.ExternalAccount, ExternalID: req.ExternalID,
		Location: req.Location, ObservedToken: req.ObservedToken, ObservedAt: req.ObservedAt, Content: raw, Title: req.Title,
		ContentType: req.ContentType, Authority: content.AuthorityMode(req.Authority), WriteEnabled: req.WriteEnabled,
		ForceNew: req.ForceNew}
	if req.ReplacesSourceID != nil {
		id, err := parseID(*req.ReplacesSourceID, "replaces_source_id")
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		cmd.ReplacesSourceID = &id
	}
	res, err := s.Content.ImportSnapshot(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if res.Outcome == content.ObsImported {
		w.Header().Set("Location", s.Prefix+"/v1/assets/"+res.Asset.ID.String())
	}
	s.writeIngestResult(w, r, res)
}

// GET /v1/sources/{sourceID}
func (s *server) getSource(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	sid, err := pathID(r, "sourceID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	src, err := s.Content.GetSource(r.Context(), p.WorkspaceID, sid)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, sourceEnvelope{toSourceDTO(src), RequestIDFrom(r.Context())})
}

// GET /v1/sources/{sourceID}/observations
func (s *server) listObservations(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	sid, err := pathID(r, "sourceID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	limit, err := queryLimit(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	pg, err := s.Content.ListObservations(r.Context(), p.WorkspaceID, sid, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]observationDTO, 0, len(pg.Items))
	for _, o := range pg.Items {
		items = append(items, toObservationDTO(o))
	}
	var next *string
	if pg.NextCursor != "" {
		next = &pg.NextCursor
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next, "request_id": RequestIDFrom(r.Context())})
}
