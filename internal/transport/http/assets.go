package httptransport

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

// ---- DTOs --------------------------------------------------------------

type assetDTO struct {
	ID             string    `json:"id"`
	WorkspaceID    string    `json:"workspace_id"`
	ContentType    string    `json:"content_type"`
	Title          string    `json:"title"`
	Slug           *string   `json:"slug"`
	Status         string    `json:"status"`
	HeadRevisionID *string   `json:"head_revision_id"`
	Version        int64     `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func toAssetDTO(a content.Asset) assetDTO {
	d := assetDTO{ID: a.ID.String(), WorkspaceID: a.WorkspaceID.String(), ContentType: a.Type, Title: a.Title,
		Status: string(a.Status), Version: a.Version, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
	if a.Slug != "" {
		d.Slug = &a.Slug
	}
	if a.HeadRevisionID != nil {
		s := a.HeadRevisionID.String()
		d.HeadRevisionID = &s
	}
	return d
}

type actorDTO struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type originalDTO struct {
	Format         string          `json:"format"`
	Raw            *string         `json:"raw,omitempty"`
	Frontmatter    json.RawMessage `json:"frontmatter,omitempty"`
	SourceMetadata json.RawMessage `json:"source_metadata,omitempty"`
}

type revisionDTO struct {
	ID                  string                     `json:"id"`
	AssetID             string                     `json:"asset_id"`
	Sequence            int64                      `json:"sequence"`
	Parents             []string                   `json:"parents"`
	SchemaVersion       int                        `json:"schema_version"`
	CanonicalizationVer int                        `json:"canonicalization_version"`
	ContentHash         string                     `json:"content_hash"`
	SourceHash          *string                    `json:"source_hash"`
	CreatedBy           actorDTO                   `json:"created_by"`
	Message             string                     `json:"message"`
	CreatedAt           time.Time                  `json:"created_at"`
	Document            *content.CanonicalDocument `json:"document,omitempty"`
	Original            *originalDTO               `json:"original,omitempty"`
}

func idStrings(ids []identity.ID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

func toRevisionDTO(r content.Revision) revisionDTO {
	o := &originalDTO{Format: string(r.Original.Format), Frontmatter: r.Original.Frontmatter,
		SourceMetadata: r.Original.SourceMetadata}
	if len(r.Original.RawBytes) > 0 {
		s := string(r.Original.RawBytes)
		o.Raw = &s
	}
	doc := r.Document
	return revisionDTO{ID: r.ID.String(), AssetID: r.AssetID.String(), Sequence: r.Sequence,
		Parents: idStrings(r.Parents), SchemaVersion: r.SchemaVersion, CanonicalizationVer: r.CanonicalizationVer,
		ContentHash: r.ContentHash, SourceHash: r.SourceHash, CreatedBy: actorDTO{r.CreatedBy.Type, r.CreatedBy.ID},
		Message: r.Message, CreatedAt: r.CreatedAt, Document: &doc, Original: o}
}

func toSummaryDTO(r content.RevisionSummary) revisionDTO {
	return revisionDTO{ID: r.ID.String(), AssetID: r.AssetID.String(), Sequence: r.Sequence,
		Parents: idStrings(r.Parents), SchemaVersion: r.SchemaVersion, CanonicalizationVer: r.CanonicalizationVer,
		ContentHash: r.ContentHash, SourceHash: r.SourceHash, CreatedBy: actorDTO{r.CreatedBy.Type, r.CreatedBy.ID},
		Message: r.Message, CreatedAt: r.CreatedAt}
}

// ---- helpers -----------------------------------------------------------

func pathID(r *http.Request, name string) (identity.ID, error) {
	id, err := identity.Parse(r.PathValue(name))
	if err != nil {
		return id, newErr(400, "invalid_id", "Path parameter "+name+" is not a valid ULID.")
	}
	return id, nil
}

func idempotencyKey(r *http.Request) (string, error) {
	k := r.Header.Get("Idempotency-Key")
	if k == "" {
		return "", newErr(400, "idempotency_key_required", "The Idempotency-Key header is required.")
	}
	if len(k) < 8 || len(k) > 128 {
		return "", newErr(400, "idempotency_key_invalid", "Idempotency-Key must be 8-128 characters.")
	}
	for _, c := range k {
		if c > unicode.MaxASCII || !unicode.IsPrint(c) {
			return "", newErr(400, "idempotency_key_invalid", "Idempotency-Key must be printable ASCII.")
		}
	}
	return k, nil
}

func decodeBody(w http.ResponseWriter, r *http.Request, max int64, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // unknown fields would otherwise be silently dropped
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return newErr(413, "payload_too_large", "Request body exceeds the size limit.")
		}
		return newErr(400, "invalid_request", "Malformed or unexpected JSON: "+err.Error())
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return newErr(400, "invalid_request", "Request body must contain a single JSON value.")
	}
	return nil
}

// ---- handlers ----------------------------------------------------------

type createAssetRequest struct {
	ContentType   string                    `json:"content_type"`
	Title         string                    `json:"title"`
	Slug          *string                   `json:"slug"`
	InitialSource *initialSource            `json:"initial_source"`
	Document      content.CanonicalDocument `json:"document"`
	Message       string                    `json:"message"`
}

type initialSource struct {
	Format         string          `json:"format"`
	Raw            string          `json:"raw"`
	Frontmatter    json.RawMessage `json:"frontmatter"`
	SourceMetadata json.RawMessage `json:"source_metadata"`
}

type createAssetResponse struct {
	Asset     assetDTO    `json:"asset"`
	Revision  revisionDTO `json:"revision"`
	Result    string      `json:"result"`
	RequestID string      `json:"request_id"`
}

func (s *server) createAsset(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	key, err := idempotencyKey(r)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	var req createAssetRequest
	if err := decodeBody(w, r, s.MaxBodyBytes, &req); err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	cmd := content.CreateAssetCommand{
		WorkspaceID: p.WorkspaceID, Actor: p.Actor, RequestID: RequestIDFrom(r.Context()), IdempotencyKey: key,
		ContentType: req.ContentType, Title: req.Title, Document: req.Document, Message: req.Message,
	}
	if req.Slug != nil {
		cmd.Slug = *req.Slug
	}
	if req.InitialSource != nil {
		f := content.SourceFormat(req.InitialSource.Format)
		if f == "" {
			f = content.FormatMarkdown
		}
		cmd.Original = &content.OriginalRepresentation{
			Format: f, RawBytes: []byte(req.InitialSource.Raw),
			Frontmatter: req.InitialSource.Frontmatter, SourceMetadata: req.InitialSource.SourceMetadata,
		}
	}
	res, err := s.Content.CreateAsset(r.Context(), cmd)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	w.Header().Set("ETag", res.Asset.ETag())
	w.Header().Set("Location", s.Prefix+"/v1/assets/"+res.Asset.ID.String())
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	writeJSON(w, http.StatusCreated, createAssetResponse{
		Asset: toAssetDTO(res.Asset), Revision: toRevisionDTO(res.Revision),
		Result: string(res.Outcome), RequestID: RequestIDFrom(r.Context()),
	})
}

func (s *server) getAsset(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id, err := pathID(r, "assetID")
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	a, err := s.Content.GetAsset(r.Context(), p.WorkspaceID, id)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	w.Header().Set("ETag", a.ETag())
	writeJSON(w, 200, struct {
		Asset     assetDTO `json:"asset"`
		RequestID string   `json:"request_id"`
	}{toAssetDTO(a), RequestIDFrom(r.Context())})
}

func (s *server) getRevision(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	aid, err := pathID(r, "assetID")
	if err == nil {
		var rid identity.ID
		if rid, err = pathID(r, "revisionID"); err == nil {
			var rev content.Revision
			if rev, err = s.Content.GetRevision(r.Context(), p.WorkspaceID, aid, rid); err == nil {
				writeJSON(w, 200, struct {
					Revision  revisionDTO `json:"revision"`
					RequestID string      `json:"request_id"`
				}{toRevisionDTO(rev), RequestIDFrom(r.Context())})
				return
			}
		}
	}
	writeError(w, r, s.Log, err)
}

func (s *server) listRevisions(w http.ResponseWriter, r *http.Request) {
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
	page, err := s.Content.ListRevisions(r.Context(), p.WorkspaceID, aid, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, r, s.Log, err)
		return
	}
	items := make([]revisionDTO, len(page.Items))
	for i, it := range page.Items {
		items[i] = toSummaryDTO(it)
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	writeJSON(w, 200, struct {
		Items      []revisionDTO `json:"items"`
		NextCursor *string       `json:"next_cursor"`
		RequestID  string        `json:"request_id"`
	}{items, next, RequestIDFrom(r.Context())})
}

func queryLimit(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, newErr(400, "invalid_limit", "limit must be a positive integer.")
	}
	return n, nil
}
