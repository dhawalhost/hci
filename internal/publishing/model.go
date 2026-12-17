// Package publishing delivers revisions to destinations through adapters.
//
// Invariants (spec §2): the delivered revision advances only after confirmed or
// reconciled remote success (11); retries never create duplicate logical
// operations (12); publication state changes are audited (13).
package publishing

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type PublicationStatus string

const (
	StatusNotPublished PublicationStatus = "not_published"
	StatusPublishing   PublicationStatus = "publishing"
	StatusDraft        PublicationStatus = "draft" // remote object exists, not public
	StatusPublished    PublicationStatus = "published"
	StatusOutOfSync    PublicationStatus = "out_of_sync"
	StatusFailed       PublicationStatus = "failed"
	StatusUnknown      PublicationStatus = "unknown"
)

type OperationType string

const (
	OpCreate    OperationType = "create"
	OpUpdate    OperationType = "update"
	OpDelete    OperationType = "delete"
	OpReconcile OperationType = "reconcile"
)

type OperationStatus string

const (
	OpQueued         OperationStatus = "queued"
	OpRunning        OperationStatus = "running"
	OpSucceeded      OperationStatus = "succeeded"
	OpRetryWait      OperationStatus = "retry_wait"
	OpNeedsReconcile OperationStatus = "needs_reconciliation"
	OpFailedTerminal OperationStatus = "failed_terminal"
	OpCancelled      OperationStatus = "cancelled"
)

// Active reports whether the operation still occupies its publication.
func (s OperationStatus) Active() bool {
	switch s {
	case OpQueued, OpRunning, OpRetryWait, OpNeedsReconcile:
		return true
	}
	return false
}

type Actor struct{ Type, ID string }

type Destination struct {
	ID           identity.ID     `json:"id"`
	WorkspaceID  identity.ID     `json:"workspace_id"`
	Kind         string          `json:"kind"`
	AccountID    string          `json:"account_id"`
	ConfigRef    string          `json:"config_ref"`
	Capabilities json.RawMessage `json:"capabilities"`
	CreatedAt    time.Time       `json:"created_at"`
}

type Publication struct {
	ID                  identity.ID       `json:"id"`
	WorkspaceID         identity.ID       `json:"workspace_id"`
	AssetID             identity.ID       `json:"asset_id"`
	DestinationID       identity.ID       `json:"destination_id"`
	RemoteContentID     string            `json:"remote_content_id"`
	RemoteURL           string            `json:"remote_url"`
	CanonicalURL        string            `json:"canonical_url"` // as reported by the destination
	RequestedCanonical  string            `json:"requested_canonical_url"`
	Draft               bool              `json:"draft"`
	DeliveredRevisionID *identity.ID      `json:"delivered_revision_id"`
	RemoteVersionToken  string            `json:"remote_version_token"`
	Status              PublicationStatus `json:"status"`
	LastVerifiedAt      *time.Time        `json:"last_verified_at"`
	LastObservation     json.RawMessage   `json:"last_observation"`
	CreatedAt           time.Time         `json:"created_at"`
	UpdatedAt           time.Time         `json:"updated_at"`
}

type Operation struct {
	ID                identity.ID     `json:"id"`
	WorkspaceID       identity.ID     `json:"workspace_id"`
	PublicationID     identity.ID     `json:"publication_id"`
	AssetID           identity.ID     `json:"asset_id"`
	Type              OperationType   `json:"type"`
	DesiredRevisionID identity.ID     `json:"desired_revision_id"`
	OverwriteRemote   bool            `json:"overwrite_remote"`
	Draft             bool            `json:"draft"`
	IdempotencyKey    string          `json:"idempotency_key"`
	RequestHash       string          `json:"-"`
	Status            OperationStatus `json:"status"`
	AttemptCount      int             `json:"attempt_count"`
	NextAttemptAt     *time.Time      `json:"next_attempt_at"`
	LeaseOwner        string          `json:"-"`
	LeaseExpiresAt    *time.Time      `json:"-"`
	LastErrorCode     string          `json:"last_error_code"`
	LastErrorMessage  string          `json:"last_error_message"`
	Actor             Actor           `json:"-"`
	RequestID         string          `json:"request_id"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type OutboxEvent struct {
	ID            identity.ID
	WorkspaceID   identity.ID
	AggregateType string
	AggregateID   identity.ID
	EventType     string
	Payload       json.RawMessage
	AvailableAt   time.Time
	Attempts      int
	CreatedAt     time.Time
}

// Claimed is an operation leased to a worker.
type Claimed struct {
	Operation
	// ReconcileFirst is set when a previous attempt may have reached the remote
	// (lease expired, or it ended ambiguously): the remote must be asked before any resend.
	ReconcileFirst bool
}

// Store is the persistence port. tx may be nil for plain reads.
type Store interface {
	CreateRequest(ctx context.Context, tx uow.Tx, r Request) error
	// GetRequest locks the row when tx is not nil.
	GetRequest(ctx context.Context, tx uow.Tx, ws, id identity.ID) (Request, error)
	ListRequests(ctx context.Context, ws identity.ID, assetID identity.ID) ([]Request, error)
	PendingRequest(ctx context.Context, tx uow.Tx, ws, assetID, destinationID identity.ID) (Request, bool, error)
	UpdateRequest(ctx context.Context, tx uow.Tx, r Request) error

	CreateDestination(ctx context.Context, tx uow.Tx, d Destination) error
	GetDestination(ctx context.Context, tx uow.Tx, ws, id identity.ID) (Destination, error)
	ListDestinations(ctx context.Context, ws identity.ID) ([]Destination, error)
	SetDestinationRef(ctx context.Context, tx uow.Tx, ws, id identity.ID, ref string) error

	CreatePublication(ctx context.Context, tx uow.Tx, p Publication) error
	// GetPublication with forUpdate=true takes the row lock that serialises operations.
	GetPublication(ctx context.Context, tx uow.Tx, ws, id identity.ID, forUpdate bool) (Publication, error)
	ListPublications(ctx context.Context, ws, assetID identity.ID) ([]Publication, error)
	UpdatePublication(ctx context.Context, tx uow.Tx, p Publication) error

	CreateOperation(ctx context.Context, tx uow.Tx, op Operation) error
	GetOperation(ctx context.Context, tx uow.Tx, ws, id identity.ID) (Operation, error)
	GetActiveOperation(ctx context.Context, tx uow.Tx, ws, publicationID identity.ID) (Operation, bool, error)
	GetOperationByKey(ctx context.Context, tx uow.Tx, ws identity.ID, key string) (Operation, bool, error)
	// ClaimOperation leases the next due operation (FOR UPDATE SKIP LOCKED).
	ClaimOperation(ctx context.Context, tx uow.Tx, now time.Time, owner string, lease time.Duration) (Claimed, bool, error)
	// UpdateOperationFenced writes op only if the caller still holds the lease for
	// this attempt; it returns ErrLeaseLost otherwise.
	UpdateOperationFenced(ctx context.Context, tx uow.Tx, op Operation) error

	InsertOutbox(ctx context.Context, tx uow.Tx, e OutboxEvent) error
	ClaimOutbox(ctx context.Context, tx uow.Tx, now time.Time, limit int) ([]OutboxEvent, error)
	MarkOutboxProcessed(ctx context.Context, tx uow.Tx, id identity.ID, now time.Time) error
	DeferOutbox(ctx context.Context, tx uow.Tx, id identity.ID, until time.Time) error
}
