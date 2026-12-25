package httptransport

import (
	"net/http"
	"time"

	"github.com/dhawalhost/hci/internal/content"
)

type sourceDTO struct {
	ID                   string     `json:"id"`
	AssetID              string     `json:"asset_id"`
	Kind                 string     `json:"kind"`
	Provider             string     `json:"provider"`
	ExternalAccount      string     `json:"external_account"`
	ExternalID           string     `json:"external_id"`
	Location             *string    `json:"location"`
	Authority            string     `json:"authority"`
	WriteEnabled         bool       `json:"write_enabled"`
	LastObservedHash     *string    `json:"last_observed_hash"`
	LastObservedAt       *time.Time `json:"last_observed_at"`
	LastObservedToken    *string    `json:"last_observed_token"`
	LastSyncedRevisionID *string    `json:"last_synced_revision_id"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

func toSourceDTO(s content.Source) sourceDTO {
	d := sourceDTO{ID: s.ID.String(), AssetID: s.AssetID.String(), Kind: string(s.Kind), Provider: s.Provider,
		ExternalAccount: s.ExternalAccount, ExternalID: s.ExternalID, Authority: string(s.Authority),
		WriteEnabled: s.WriteEnabled, LastObservedHash: s.LastObservedHash, LastObservedAt: s.LastObservedAt, LastObservedToken: s.LastObservedToken, LastSyncedRevisionID: idPtr(s.LastSyncedRevisionID),
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}
	if s.Location != "" {
		d.Location = &s.Location
	}
	return d
}

type sourceEnvelope struct {
	Source    sourceDTO `json:"source"`
	RequestID string    `json:"request_id"`
}

type registerSourceRequest struct {
	Kind            string `json:"kind"`
	Provider        string `json:"provider"`
	ExternalAccount string `json:"external_account"`
	ExternalID      string `json:"external_id"`
	Location        string `json:"location"`
	Authority       string `json:"authority"`
	WriteEnabled    bool   `json:"write_enabled"`
}

func (s *server) registerSource(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	aid, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req registerSourceRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	src, err := s.Content.RegisterSource(r.Context(), content.RegisterSourceCommand{
		WorkspaceID: p.WorkspaceID, AssetID: aid, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()),
		Kind: content.SourceKind(req.Kind), Provider: req.Provider, ExternalAccount: req.ExternalAccount,
		ExternalID: req.ExternalID, Location: req.Location, Authority: content.AuthorityMode(req.Authority),
		WriteEnabled: req.WriteEnabled,
	})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	w.Header().Set("Location", s.Prefix+"/v1/sources/"+src.ID.String())
	writeJSON(w, http.StatusCreated, sourceEnvelope{toSourceDTO(src), RequestIDFrom(r.Context())})
}

func (s *server) listSources(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	aid, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	list, err := s.Content.ListSources(r.Context(), p.WorkspaceID, aid)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]sourceDTO, len(list))
	for i, x := range list {
		items[i] = toSourceDTO(x)
	}
	writeJSON(w, 200, struct {
		Items     []sourceDTO `json:"items"`
		RequestID string      `json:"request_id"`
	}{items, RequestIDFrom(r.Context())})
}

type updateSourceRequest struct {
	Location     *string `json:"location"`
	Authority    *string `json:"authority"`
	WriteEnabled *bool   `json:"write_enabled"`
}

func (s *server) updateSource(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	sid, err := pathID(r, "sourceID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req updateSourceRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := content.UpdateSourceCommand{WorkspaceID: p.WorkspaceID, SourceID: sid, Actor: p.Actor,
		RequestID: RequestIDFrom(r.Context()), Location: req.Location, WriteEnabled: req.WriteEnabled}
	if req.Authority != nil {
		a := content.AuthorityMode(*req.Authority)
		cmd.Authority = &a
	}
	src, err := s.Content.UpdateSource(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, 200, sourceEnvelope{toSourceDTO(src), RequestIDFrom(r.Context())})
}
