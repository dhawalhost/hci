package content

import (
	"errors"
	"fmt"
	"github.com/dhawalhost/hci/internal/identity"
)

var (
	ErrAssetNotFound     = errors.New("asset not found")
	ErrRevisionNotFound  = errors.New("revision not found")
	ErrSlugConflict      = errors.New("slug already in use in workspace")
	ErrStaleVersion      = errors.New("asset version is stale")
	ErrParentInvalid     = errors.New("revision parents invalid")
	ErrSchemaUnsupported = errors.New("document schema unsupported")
	ErrInvalidCursor     = errors.New("invalid cursor")
)

// ValidationError is a client-correctable input problem.
type ValidationError struct {
	Code   string // stable machine code
	Field  string
	Reason string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s: %s", e.Code, e.Field, e.Reason)
}

func invalid(field, reason string) error {
	return &ValidationError{Code: "validation_failed", Field: field, Reason: reason}
}

// M2 sentinels.
var (
	ErrSourceNotFound        = errors.New("source not found")
	ErrSourceReadOnly        = errors.New("source is read-only")
	ErrSourceWriteNotGranted = errors.New("source has no write grant")
	ErrSourceAlreadyBound    = errors.New("external source identity already bound")
	ErrStaleObservation      = errors.New("observation is older than the source's latest observation")
	ErrObservationTokenReuse = errors.New("observation token already used with different content")
	ErrLocationInUse         = errors.New("location is already tracked by another source")
	ErrConflictNotFound      = errors.New("conflict not found")
	ErrConflictNotOpen       = errors.New("conflict is not open")
	ErrMergeExcludesHead     = errors.New("merge does not include the expected head in its ancestry")
	ErrResolutionInvalid     = errors.New("conflict resolution invalid")
)

// HeadMovedError reports that the asset head differs from the caller's expectation.
type HeadMovedError struct{ Current identity.ID }

func (e *HeadMovedError) Error() string { return "head moved: current head is " + e.Current.String() }

// IdentityCandidate is an existing source whose last observed content equals a
// snapshot arriving under an unknown identity (a possible rename).
type IdentityCandidate struct {
	SourceID identity.ID `json:"source_id"`
	AssetID  identity.ID `json:"asset_id"`
	Location string      `json:"location"`
}

// IdentityAmbiguousError means the server will not guess whether a snapshot is a
// renamed file or a new one; the caller must say so explicitly (spec §17.3).
type IdentityAmbiguousError struct{ Candidates []IdentityCandidate }

func (e *IdentityAmbiguousError) Error() string {
	return "snapshot may be a renamed file: identity must be resolved explicitly"
}
