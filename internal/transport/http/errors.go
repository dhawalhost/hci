package httptransport

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/newsletter"
	"github.com/dhawalhost/hci/internal/plugins"
	"github.com/dhawalhost/hci/internal/publishing"
)

type apiError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func newErr(status int, code, msg string) *apiError {
	return &apiError{Status: status, Code: code, Message: msg}
}

type errorBody struct {
	Error     errorInner `json:"error"`
	RequestID string     `json:"request_id"`
}
type errorInner struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// toAPIError maps domain errors to the stable envelope. Unknown errors become
// a generic internal_error; details are logged, never returned.
func toAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var ve *content.ValidationError
	var hm *content.HeadMovedError
	var amb *content.IdentityAmbiguousError
	var pe *content.ParseError
	var inprog *publishing.OperationInProgressError
	switch {
	case errors.As(err, &hm):
		return &apiError{Status: 409, Code: "head_moved", Message: "The asset head moved since the merge was prepared.",
			Details: map[string]any{"current_head_revision_id": hm.Current.String()}}
	case errors.Is(err, content.ErrParentInvalid):
		return newErr(422, "revision_parent_invalid", err.Error())
	case errors.Is(err, content.ErrMergeExcludesHead):
		return newErr(422, "merge_excludes_head", "The merge must descend from the expected head revision.")
	case errors.Is(err, content.ErrSourceNotFound):
		return newErr(404, "source_not_found", "Source not found.")
	case errors.Is(err, content.ErrSourceReadOnly):
		return newErr(422, "source_read_only", "The source is read-only and cannot write revisions.")
	case errors.Is(err, content.ErrSourceWriteNotGranted):
		return newErr(403, "source_write_not_granted", "Write access has not been granted to this source.")
	case errors.Is(err, content.ErrSourceAlreadyBound):
		return newErr(409, "source_already_bound", "This external source identity is already registered in the workspace.")
	case errors.Is(err, content.ErrObservationTokenReuse):
		return newErr(409, "observation_token_reused", "This observation token was already recorded for the source with different content.")
	case errors.Is(err, content.ErrLocationInUse):
		return newErr(409, "location_in_use", "Another source in this account already tracks that location.")
	case errors.As(err, &amb):
		cands := make([]map[string]string, 0, len(amb.Candidates))
		for _, c := range amb.Candidates {
			cands = append(cands, map[string]string{"source_id": c.SourceID.String(), "asset_id": c.AssetID.String(), "location": c.Location})
		}
		return &apiError{Status: 409, Code: "identity_ambiguous", Message: amb.Error() + " Retry with replaces_source_id (same file) or force_new=true (new file).",
			Details: map[string]any{"candidates": cands}}
	case errors.As(err, &pe):
		return newErr(422, "snapshot_unparseable", err.Error())
	case errors.Is(err, newsletter.ErrNobody):
		return newErr(404, "subscriber_not_found", "There is no such subscriber.")
	case errors.Is(err, plugins.ErrNotFound):
		return newErr(404, "webhook_not_found", "There is no such webhook.")
	case errors.Is(err, plugins.ErrBlockedAddress):
		return newErr(422, "validation_failed", "url: that address is not on the public internet.")
	case errors.Is(err, plugins.ErrSettings):
		return newErr(422, "validation_failed", err.Error())
	case errors.Is(err, plugins.ErrNoSecrets):
		return newErr(422, "webhooks_unavailable", "Webhooks are not set up on this server: HCI_SECRETS_KEY is missing.")
	case errors.Is(err, publishing.ErrApprovalRequired):
		return newErr(403, "approval_required", "A person must approve publication.")
	case errors.Is(err, publishing.ErrRequestStale):
		return newErr(409, "revision_not_head", "The revision is not the latest one. Read the post again and ask for the latest.")
	case errors.Is(err, publishing.ErrDestinationNotFound):
		return newErr(404, "destination_not_found", "Destination not found.")
	case errors.Is(err, publishing.ErrDestinationExists):
		return newErr(409, "destination_exists", "A destination of this kind and account is already registered.")
	case errors.Is(err, publishing.ErrUnknownKind):
		return newErr(422, "destination_kind_unsupported", "No adapter is available for this destination kind.")
	case errors.Is(err, publishing.ErrPublicationNotFound):
		return newErr(404, "publication_not_found", "Publication not found.")
	case errors.Is(err, publishing.ErrPublicationExists):
		return newErr(409, "publication_exists", "This asset already has a publication for that destination.")
	case errors.Is(err, publishing.ErrOperationNotFound):
		return newErr(404, "operation_not_found", "Operation not found.")
	case errors.Is(err, publishing.ErrStateInvalid):
		return newErr(409, "publication_state_invalid", err.Error())
	case errors.Is(err, publishing.ErrCapability):
		return newErr(422, "destination_capability_unsupported", "The destination does not support this operation.")
	case errors.As(err, &inprog):
		return &apiError{Status: 409, Code: "operation_in_progress", Message: "Another operation is in progress for this publication.",
			Details: map[string]any{"operation_id": inprog.OperationID.String()}}
	case errors.Is(err, content.ErrConflictNotFound):
		return newErr(404, "conflict_not_found", "Conflict not found.")
	case errors.Is(err, content.ErrConflictNotOpen):
		return newErr(409, "conflict_not_open", "The conflict is no longer open.")
	case errors.Is(err, content.ErrResolutionInvalid):
		return newErr(422, "conflict_resolution_invalid", err.Error())
	case errors.As(err, &ve):
		return &apiError{Status: 422, Code: ve.Code, Message: ve.Field + ": " + ve.Reason,
			Details: map[string]any{"field": ve.Field}}
	case errors.Is(err, content.ErrSchemaUnsupported):
		return newErr(422, "document_schema_unsupported", "The document schema version is not supported.")
	case errors.Is(err, content.ErrAssetNotFound):
		return newErr(404, "asset_not_found", "Asset not found.")
	case errors.Is(err, content.ErrRevisionNotFound):
		return newErr(404, "revision_not_found", "Revision not found.")
	case errors.Is(err, content.ErrSlugConflict):
		return newErr(409, "slug_conflict", "The slug is already used in this workspace.")
	case errors.Is(err, content.ErrInvalidCursor):
		return newErr(400, "invalid_cursor", "The pagination cursor is invalid.")
	case errors.Is(err, idempotency.ErrKeyReused):
		return newErr(409, "idempotency_key_reused", "The Idempotency-Key was already used with a different request.")
	case errors.Is(err, identity.ErrInvalidID):
		return newErr(400, "invalid_id", "Malformed identifier.")
	}
	return newErr(500, "internal_error", "Internal error.")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	ae := toAPIError(err)
	if ae.Status >= 500 {
		log.ErrorContext(r.Context(), "request failed", "err", err, "request_id", RequestIDFrom(r.Context()))
	}
	writeJSON(w, ae.Status, errorBody{
		Error:     errorInner{Code: ae.Code, Message: ae.Message, Details: ae.Details},
		RequestID: RequestIDFrom(r.Context()),
	})
}
