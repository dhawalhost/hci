package httptransport

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/dhawalhost/hci/internal/auth"
	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

// ---- DTOs ----------------------------------------------------------------

type conflictDTO struct {
	ID                   string     `json:"id"`
	AssetID              string     `json:"asset_id"`
	BaseRevisionID       string     `json:"base_revision_id"`
	CandidateRevisionID  string     `json:"candidate_revision_id"`
	CompetingRevisionID  *string    `json:"competing_revision_id"`
	SourceID             *string    `json:"source_id"`
	Status               string     `json:"status"`
	ResolutionRevisionID *string    `json:"resolution_revision_id"`
	DetectedAt           time.Time  `json:"detected_at"`
	ResolvedAt           *time.Time `json:"resolved_at"`
}

func toConflictDTO(c content.Conflict) conflictDTO {
	return conflictDTO{ID: c.ID.String(), AssetID: c.AssetID.String(), BaseRevisionID: c.BaseRevisionID.String(),
		CandidateRevisionID: c.CandidateRevisionID.String(), CompetingRevisionID: idPtr(c.CompetingRevisionID),
		SourceID: idPtr(c.SourceID), Status: string(c.Status), ResolutionRevisionID: idPtr(c.ResolutionRevisionID),
		DetectedAt: c.DetectedAt, ResolvedAt: c.ResolvedAt}
}

func idPtr(id *identity.ID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

type revisionResultResponse struct {
	Asset     assetDTO     `json:"asset"`
	Revision  revisionDTO  `json:"revision"`
	Result    string       `json:"result"`
	Conflict  *conflictDTO `json:"conflict"`
	RequestID string       `json:"request_id"`
}

type originalReq struct {
	Format         string          `json:"format"`
	Raw            string          `json:"raw"`
	Frontmatter    json.RawMessage `json:"frontmatter"`
	SourceMetadata json.RawMessage `json:"source_metadata"`
}

func (o *originalReq) domain() *content.OriginalRepresentation {
	if o == nil {
		return nil
	}
	f := content.SourceFormat(o.Format)
	if f == "" {
		f = content.FormatMarkdown
	}
	return &content.OriginalRepresentation{Format: f, RawBytes: []byte(o.Raw), Frontmatter: o.Frontmatter, SourceMetadata: o.SourceMetadata}
}

func parseID(v, field string) (identity.ID, error) {
	id, err := identity.Parse(v)
	if err != nil {
		return id, &content.ValidationError{Code: "validation_failed", Field: field, Reason: "not a valid ULID"}
	}
	return id, nil
}

// ---- POST /assets/{id}/revisions -----------------------------------------

type proposeRevisionRequest struct {
	BaseRevisionID string                    `json:"base_revision_id"`
	AllowBranch    *bool                     `json:"allow_branch"`
	SourceID       *string                   `json:"source_id"`
	Message        string                    `json:"message"`
	Original       *originalReq              `json:"original"`
	Document       content.CanonicalDocument `json:"document"`
}

func (s *server) proposeRevision(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	assetID, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	key, err := idempotencyKey(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req proposeRevisionRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	// Speaking for a source moves its sync state, which is not drafting.
	if p.Actor.Type == auth.ActorAgent && req.SourceID != nil {
		writeError(w, r, s.Log, newErr(403, "not_allowed_for_agent", "Agents cannot write on behalf of a source."))
		return
	}
	if req.BaseRevisionID == "" {
		writeError(w, r, s.Log, newErr(428, "precondition_required", "base_revision_id is required: the base is never inferred from the head."))
		return
	}
	base, err := parseID(req.BaseRevisionID, "base_revision_id")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if req.AllowBranch == nil {
		writeError(w, r, s.Log, &content.ValidationError{Code: "validation_failed", Field: "allow_branch", Reason: "required"})
		return
	}
	cmd := content.CreateRevisionCommand{
		WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()), IdempotencyKey: key,
		AssetID: assetID, BaseRevisionID: base, AllowBranch: *req.AllowBranch,
		Original: req.Original.domain(), Document: req.Document, Message: req.Message,
	}
	if req.SourceID != nil {
		sid, err := parseID(*req.SourceID, "source_id")
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		cmd.SourceID = &sid
	}
	res, err := s.Content.CreateRevision(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.writeRevisionResult(w, r, res)
}

func (s *server) writeRevisionResult(w http.ResponseWriter, r *http.Request, res content.RevisionResult) {
	w.Header().Set("ETag", res.Asset.ETag())
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	rid := RequestIDFrom(r.Context())
	if res.Outcome == content.OutcomeConflictDetect {
		d := map[string]any{
			"current_head_revision_id": res.Asset.HeadRevisionID.String(),
			"candidate_revision_id":    res.Revision.ID.String(),
			"conflict_id":              res.Conflict.ID.String(),
		}
		writeJSON(w, http.StatusConflict, errorBody{
			Error:     errorInner{Code: "revision_base_stale", Message: "The supplied base revision is not the current head.", Details: d},
			RequestID: rid,
		})
		return
	}
	out := revisionResultResponse{Asset: toAssetDTO(res.Asset), Revision: toRevisionDTO(res.Revision),
		Result: string(res.Outcome), RequestID: rid}
	if res.Conflict != nil {
		c := toConflictDTO(*res.Conflict)
		out.Conflict = &c
	}
	writeJSON(w, http.StatusCreated, out)
}

// ---- POST /assets/{id}/merges --------------------------------------------

type mergeRequest struct {
	ParentRevisionIDs      []string                  `json:"parent_revision_ids"`
	ExpectedHeadRevisionID string                    `json:"expected_head_revision_id"`
	Message                string                    `json:"message"`
	Original               *originalReq              `json:"original"`
	Document               content.CanonicalDocument `json:"document"`
}

func (s *server) createMerge(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	assetID, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	key, err := idempotencyKey(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req mergeRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	if req.ExpectedHeadRevisionID == "" {
		writeError(w, r, s.Log, newErr(428, "precondition_required", "expected_head_revision_id is required for merges."))
		return
	}
	head, err := parseID(req.ExpectedHeadRevisionID, "expected_head_revision_id")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	parents := make([]identity.ID, len(req.ParentRevisionIDs))
	for i, ps := range req.ParentRevisionIDs {
		if parents[i], err = parseID(ps, "parent_revision_ids"); err != nil {
			writeError(w, r, s.Log, err)
			return
		}
	}
	res, err := s.Content.CreateMergeRevision(r.Context(), content.CreateMergeRevisionCommand{
		WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()), IdempotencyKey: key,
		AssetID: assetID, ParentRevisionIDs: parents, ExpectedHeadID: head, Original: req.Original.domain(),
		Document: req.Document, Message: req.Message,
	})
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	s.writeRevisionResult(w, r, res)
}

// ---- conflicts -----------------------------------------------------------

func (s *server) listConflicts(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	aid, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	limit, err := queryLimit(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	page, err := s.Content.ListConflicts(r.Context(), p.WorkspaceID, aid,
		content.ConflictStatus(r.URL.Query().Get("status")), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]conflictDTO, len(page.Items))
	for i, c := range page.Items {
		items[i] = toConflictDTO(c)
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	writeJSON(w, 200, struct {
		Items      []conflictDTO `json:"items"`
		NextCursor *string       `json:"next_cursor"`
		RequestID  string        `json:"request_id"`
	}{items, next, RequestIDFrom(r.Context())})
}

type resolveRequest struct {
	Action               string  `json:"action"`
	ResolutionRevisionID *string `json:"resolution_revision_id"`
	Message              string  `json:"message"`
}

func (s *server) resolveConflict(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	cid, err := pathID(r, "conflictID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req resolveRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := content.ResolveConflictCommand{WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()),
		ConflictID: cid, Action: content.ResolutionAction(req.Action), Message: req.Message}
	if req.ResolutionRevisionID != nil {
		rid, err := parseID(*req.ResolutionRevisionID, "resolution_revision_id")
		if err != nil {
			writeError(w, r, s.Log, err)
			return
		}
		cmd.ResolutionRevisionID = &rid
	}
	c, err := s.Content.ResolveConflict(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	writeJSON(w, 200, struct {
		Conflict  conflictDTO `json:"conflict"`
		RequestID string      `json:"request_id"`
	}{toConflictDTO(c), RequestIDFrom(r.Context())})
}
