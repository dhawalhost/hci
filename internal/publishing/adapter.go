package publishing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dhawalhost/hci/internal/content"
	"github.com/dhawalhost/hci/internal/identity"
)

// Target identifies the destination a call is scoped to (tenant isolation at the remote).
type Target struct {
	WorkspaceID   identity.ID
	DestinationID identity.ID
	AccountID     string
	ConfigRef     string // secret reference, never a credential
}

type Capabilities struct {
	Update                bool   `json:"update"`
	Delete                bool   `json:"delete"`
	IdempotencyReference  bool   `json:"idempotency_reference"`  // FindByIdempotencyReference is reliable
	OptimisticConcurrency bool   `json:"optimistic_concurrency"` // honours ExpectedVersionToken
	UnsupportedBlocks     string `json:"unsupported_blocks"`     // how unsupported blocks are rendered
	Draft                 bool   `json:"draft"`                  // implements Drafter
	CanonicalURL          bool   `json:"canonical_url"`          // stores and reports PublishRequest.CanonicalURL
}

type PublishRequest struct {
	Target       Target
	AssetID      identity.ID
	RemoteID     string // empty on create
	OperationRef string // stable per logical operation; the remote's idempotency reference
	Title        string
	Slug         string
	Document     content.CanonicalDocument
	ContentHash  string
	CanonicalURL string // empty = destination default
	Draft        bool   // deliver without making it public
	// ExpectedVersionToken is the remote version this update is based on. Empty = overwrite.
	ExpectedVersionToken string
}

type DeleteRequest struct {
	Target       Target
	RemoteID     string
	OperationRef string
}

type RemotePublication struct {
	RemoteID     string
	URL          string
	CanonicalURL string
	VersionToken string
	// ContentHash is the canonical content hash recomputed from what the remote
	// actually stores, not echoed from the request.
	ContentHash string
	Slug        string
	Draft       bool // only reported by GetDraft
}

// Drafter is implemented by adapters with Capabilities.Draft. GetDraft reads the
// object whether or not it is public and sets RemotePublication.Draft.
type Drafter interface {
	GetDraft(ctx context.Context, t Target, remoteID string) (RemotePublication, error)
}

// Adapter is a destination integration. Calls must be safe to retry with the
// same OperationRef: a remote that cannot dedupe must report that through
// Capabilities so the worker reconciles instead of resending.
type Adapter interface {
	Capabilities(ctx context.Context) (Capabilities, error)
	// Fingerprint is the ContentHash that Get must report once req is delivered.
	// A destination that stores the canonical document returns req.ContentHash; one
	// that stores a rendering returns a hash of that rendering.
	Fingerprint(req PublishRequest) (string, error)
	Create(ctx context.Context, req PublishRequest) (RemotePublication, error)
	Update(ctx context.Context, req PublishRequest) (RemotePublication, error)
	Delete(ctx context.Context, req DeleteRequest) error
	Get(ctx context.Context, t Target, remoteID string) (RemotePublication, error)
	FindByIdempotencyReference(ctx context.Context, t Target, ref string) (RemotePublication, bool, error)
}

// Class is how the worker must react to an adapter failure (spec §12).
type Class string

const (
	// ClassRetryable: definitely not applied (pre-send failure, 5xx that guarantees no effect).
	ClassRetryable Class = "retryable"
	// ClassRateLimited: back off for RetryAfter.
	ClassRateLimited Class = "rate_limited"
	// ClassAmbiguous: the request may have been applied (timeout after send). Reconcile.
	ClassAmbiguous Class = "ambiguous"
	// ClassTerminal: validation-style failure; retrying cannot help.
	ClassTerminal Class = "terminal"
	// ClassAuth: credentials expired; pause and wait for re-authentication.
	ClassAuth Class = "auth"
	// ClassUnsupported: the destination cannot do this (capability limitation).
	ClassUnsupported Class = "unsupported"
	// ClassNotFound: the remote object does not exist.
	ClassNotFound Class = "not_found"
	// ClassRemoteChanged: the remote changed since our baseline; refuse to overwrite.
	ClassRemoteChanged Class = "remote_changed"
)

type AdapterError struct {
	Class      Class
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *AdapterError) Error() string {
	return fmt.Sprintf("adapter %s (%s): %s", e.Class, e.Code, e.Message)
}

func NewAdapterError(c Class, code, msg string) *AdapterError {
	return &AdapterError{Class: c, Code: code, Message: msg}
}

// classify maps any error to an *AdapterError. Unknown errors are treated as
// ambiguous: never assume a failed call had no effect.
func classify(err error) *AdapterError {
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	return &AdapterError{Class: ClassAmbiguous, Code: "unclassified", Message: err.Error()}
}

// Registry resolves adapters by destination kind.
type Registry map[string]Adapter

// Dynamic finds adapters that are not built in, such as those a plugin
// provides. It is asked only when the Registry has no adapter for the kind, so a
// plugin can never replace a built-in destination. found is false when nothing
// provides the kind in that workspace; err is for lookups that failed.
type Dynamic interface {
	Adapter(ctx context.Context, ws identity.ID, kind string) (ad Adapter, found bool, err error)
}

// lookup finds the adapter for a workspace's destination kind.
func lookup(ctx context.Context, reg Registry, dyn Dynamic, ws identity.ID, kind string) (Adapter, bool, error) {
	if ad, ok := reg[kind]; ok {
		return ad, true, nil
	}
	if dyn == nil {
		return nil, false, nil
	}
	return dyn.Adapter(ctx, ws, kind)
}

// ConfigValidator is implemented by adapters that need a valid config_ref at
// destination registration.
type ConfigValidator interface {
	ValidateConfig(configRef string) error
}
