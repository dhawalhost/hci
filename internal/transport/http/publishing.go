package httptransport

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/publishing"
)

type destinationDTO struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	AccountID    string          `json:"account_id"`
	ConfigRef    *string         `json:"config_ref"`
	Capabilities json.RawMessage `json:"capabilities"`
	CreatedAt    time.Time       `json:"created_at"`
}

func toDestinationDTO(d publishing.Destination) destinationDTO {
	o := destinationDTO{ID: d.ID.String(), Kind: d.Kind, AccountID: d.AccountID, Capabilities: d.Capabilities, CreatedAt: d.CreatedAt}
	if d.ConfigRef != "" {
		o.ConfigRef = &d.ConfigRef
	}
	return o
}

type publicationDTO struct {
	ID                  string          `json:"id"`
	AssetID             string          `json:"asset_id"`
	DestinationID       string          `json:"destination_id"`
	Status              string          `json:"status"`
	RemoteContentID     *string         `json:"remote_content_id"`
	RemoteURL           *string         `json:"remote_url"`
	CanonicalURL        *string         `json:"canonical_url"`
	RequestedCanonical  *string         `json:"requested_canonical_url"`
	Draft               bool            `json:"draft"`
	DeliveredRevisionID *string         `json:"delivered_revision_id"`
	RemoteVersionToken  *string         `json:"remote_version_token"`
	LastVerifiedAt      *time.Time      `json:"last_verified_at"`
	LastObservation     json.RawMessage `json:"last_observation"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func toPublicationDTO(p publishing.Publication) publicationDTO {
	return publicationDTO{ID: p.ID.String(), AssetID: p.AssetID.String(), DestinationID: p.DestinationID.String(), Status: string(p.Status),
		RemoteContentID: strp(p.RemoteContentID), RemoteURL: strp(p.RemoteURL), CanonicalURL: strp(p.CanonicalURL),
		RequestedCanonical: strp(p.RequestedCanonical), Draft: p.Draft,
		DeliveredRevisionID: idPtr(p.DeliveredRevisionID), RemoteVersionToken: strp(p.RemoteVersionToken),
		LastVerifiedAt: p.LastVerifiedAt, LastObservation: p.LastObservation, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
}

type operationDTO struct {
	ID                string     `json:"id"`
	PublicationID     string     `json:"publication_id"`
	Type              string     `json:"type"`
	DesiredRevisionID string     `json:"desired_revision_id"`
	OverwriteRemote   bool       `json:"overwrite_remote"`
	Draft             bool       `json:"draft"`
	Status            string     `json:"status"`
	AttemptCount      int        `json:"attempt_count"`
	NextAttemptAt     *time.Time `json:"next_attempt_at"`
	LastErrorCode     *string    `json:"last_error_code"`
	LastErrorMessage  *string    `json:"last_error_message"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

func toOperationDTO(o publishing.Operation) operationDTO {
	return operationDTO{ID: o.ID.String(), PublicationID: o.PublicationID.String(), Type: string(o.Type),
		DesiredRevisionID: o.DesiredRevisionID.String(), OverwriteRemote: o.OverwriteRemote, Draft: o.Draft, Status: string(o.Status),
		AttemptCount: o.AttemptCount, NextAttemptAt: o.NextAttemptAt, LastErrorCode: strp(o.LastErrorCode),
		LastErrorMessage: strp(o.LastErrorMessage), CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt}
}

func pubActor(p auth.Principal) publishing.Actor {
	return publishing.Actor{Type: p.Actor.Type, ID: p.Actor.ID}
}

// POST /v1/destinations
func (s *server) registerDestination(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	var req struct {
		Kind      string `json:"kind"`
		AccountID string `json:"account_id"`
		ConfigRef string `json:"config_ref"`
	}
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	d, err := s.Publishing.RegisterDestination(r.Context(), publishing.RegisterDestinationCommand{WorkspaceID: p.WorkspaceID,
		Actor: pubActor(p), RequestID: RequestIDFrom(r.Context()), Kind: req.Kind, AccountID: req.AccountID, ConfigRef: req.ConfigRef})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"destination": toDestinationDTO(d), "request_id": RequestIDFrom(r.Context())})
}

// GET /v1/destinations
func (s *server) listDestinations(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	ds, err := s.Publishing.ListDestinations(r.Context(), p.WorkspaceID)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]destinationDTO, 0, len(ds))
	for _, d := range ds {
		items = append(items, toDestinationDTO(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}

// POST /v1/assets/{assetID}/publications
func (s *server) createPublication(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	aid, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req struct {
		DestinationID string `json:"destination_id"`
		CanonicalURL  string `json:"canonical_url"`
	}
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	did, err := parseID(req.DestinationID, "destination_id")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	pub, err := s.Publishing.CreatePublication(r.Context(), publishing.CreatePublicationCommand{WorkspaceID: p.WorkspaceID, Actor: pubActor(p),
		RequestID: RequestIDFrom(r.Context()), AssetID: aid, DestinationID: did, CanonicalURL: req.CanonicalURL})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	w.Header().Set("Location", s.Prefix+"/v1/publications/"+pub.ID.String())
	writeJSON(w, http.StatusCreated, map[string]any{"publication": toPublicationDTO(pub), "request_id": RequestIDFrom(r.Context())})
}

// GET /v1/assets/{assetID}/publications
func (s *server) listPublications(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	aid, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	ps, err := s.Publishing.ListPublications(r.Context(), p.WorkspaceID, aid)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]publicationDTO, 0, len(ps))
	for _, x := range ps {
		items = append(items, toPublicationDTO(x))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "request_id": RequestIDFrom(r.Context())})
}

// GET /v1/publications/{publicationID}
func (s *server) getPublication(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "publicationID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	pub, err := s.Publishing.GetPublication(r.Context(), p.WorkspaceID, id)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"publication": toPublicationDTO(pub), "request_id": RequestIDFrom(r.Context())})
}

// POST /v1/publications/{publicationID}/operations
func (s *server) enqueueOperation(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "publicationID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	key, err := idempotencyKey(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req struct {
		Type              string  `json:"type"`
		DesiredRevisionID *string `json:"desired_revision_id"`
		OverwriteRemote   bool    `json:"overwrite_remote"`
		Draft             bool    `json:"draft"`
	}
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := publishing.EnqueueCommand{WorkspaceID: p.WorkspaceID, Actor: pubActor(p), RequestID: RequestIDFrom(r.Context()),
		IdempotencyKey: key, PublicationID: id, Type: publishing.OperationType(req.Type), OverwriteRemote: req.OverwriteRemote, Draft: req.Draft}
	if req.DesiredRevisionID != nil {
		rid, err := parseID(*req.DesiredRevisionID, "desired_revision_id")
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		cmd.DesiredRevisionID = &rid
	}
	res, err := s.Publishing.EnqueueOperation(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.Header().Set("Location", s.Prefix+"/v1/operations/"+res.Operation.ID.String())
	writeJSON(w, http.StatusAccepted, map[string]any{"operation": toOperationDTO(res.Operation), "request_id": RequestIDFrom(r.Context())})
}

// GET /v1/operations/{operationID}
func (s *server) getOperation(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "operationID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	op, err := s.Publishing.GetOperation(r.Context(), p.WorkspaceID, id)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"operation": toOperationDTO(op), "request_id": RequestIDFrom(r.Context())})
}
