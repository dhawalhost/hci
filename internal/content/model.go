package content

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

type AssetStatus string

const (
	StatusDraft    AssetStatus = "draft"
	StatusActive   AssetStatus = "active"
	StatusArchived AssetStatus = "archived"
	StatusDeleted  AssetStatus = "deleted"
)

// Struct tags on Asset/Revision exist only for the idempotency replay snapshot
// stored by the service; the HTTP layer uses its own DTOs.
type Asset struct {
	ID             identity.ID  `json:"id"`
	WorkspaceID    identity.ID  `json:"workspace_id"`
	Type           string       `json:"type"`
	Title          string       `json:"title"`
	Slug           string       `json:"slug"` // "" = none
	Status         AssetStatus  `json:"status"`
	HeadRevisionID *identity.ID `json:"head_revision_id"`
	Version        int64        `json:"version"` // optimistic concurrency
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
}

// ETag is the strong validator for the asset's head state.
func (a Asset) ETag() string {
	head := "none"
	if a.HeadRevisionID != nil {
		head = a.HeadRevisionID.String()
	}
	return `"asset-v` + itoa(a.Version) + `-head-` + head + `"`
}

// Actor is the authenticated principal performing a command.
type Actor struct {
	Type string `json:"type"` // user | service | agent | system
	ID   string `json:"id"`
}

type RevisionKind int

const (
	KindInitial RevisionKind = iota
	KindNormal
	KindMerge
)

type Revision struct {
	ID                  identity.ID            `json:"id"`
	WorkspaceID         identity.ID            `json:"workspace_id"`
	AssetID             identity.ID            `json:"asset_id"`
	Sequence            int64                  `json:"sequence"` // per-asset display order, not causal
	Parents             []identity.ID          `json:"parents"`
	SchemaVersion       int                    `json:"schema_version"`
	CanonicalizationVer int                    `json:"canonicalization_version"`
	Document            CanonicalDocument      `json:"document"`
	Original            OriginalRepresentation `json:"original"`
	ContentHash         string                 `json:"content_hash"`
	SourceHash          *string                `json:"source_hash"`
	CreatedBy           Actor                  `json:"created_by"`
	Message             string                 `json:"message"`
	CreatedAt           time.Time              `json:"created_at"`
}

// RevisionSummary is a Revision without bodies, for listings.
type RevisionSummary struct {
	ID                  identity.ID
	AssetID             identity.ID
	Sequence            int64
	Parents             []identity.ID
	SchemaVersion       int
	CanonicalizationVer int
	ContentHash         string
	SourceHash          *string
	CreatedBy           Actor
	Message             string
	CreatedAt           time.Time
}

// Repository ports. Implemented by persistence adapters.

type AssetRepository interface {
	Get(ctx context.Context, workspaceID, assetID identity.ID) (Asset, error)
	// List returns the most recently updated assets, newest first.
	List(ctx context.Context, workspaceID identity.ID, limit int) ([]Asset, error)
	GetForUpdate(ctx context.Context, tx uow.Tx, workspaceID, assetID identity.ID) (Asset, error)
	Create(ctx context.Context, tx uow.Tx, asset Asset) error
	// UpdateHead advances the head iff the stored version equals expectedVersion,
	// incrementing version. Returns ErrStaleVersion otherwise.
	UpdateHead(ctx context.Context, tx uow.Tx, workspaceID, assetID identity.ID, expectedVersion int64, revisionID identity.ID, now time.Time) error
}

type RevisionRepository interface {
	Create(ctx context.Context, tx uow.Tx, revision Revision) error
	AddParents(ctx context.Context, tx uow.Tx, workspaceID, assetID, revisionID identity.ID, parents []identity.ID) error
	Get(ctx context.Context, workspaceID, assetID, revisionID identity.ID) (Revision, error)
	// List returns summaries ordered by sequence ascending, strictly after
	// afterSequence. It returns up to limit items.
	List(ctx context.Context, workspaceID, assetID identity.ID, afterSequence int64, limit int) ([]RevisionSummary, error)

	// M2. All are tx-aware reads; tx may be nil to read outside a transaction.

	// NextSequence returns max(sequence)+1. Callers must hold the asset row lock.
	NextSequence(ctx context.Context, tx uow.Tx, assetID identity.ID) (int64, error)
	// ExistsAll reports whether every id is a revision of the asset in the workspace.
	ExistsAll(ctx context.Context, tx uow.Tx, workspaceID, assetID identity.ID, ids []identity.ID) (bool, error)
	// IsAncestor reports whether ancestor is a strict ancestor of descendant
	// following parent edges. Terminates on any graph (set-based recursion).
	IsAncestor(ctx context.Context, tx uow.Tx, workspaceID, assetID, ancestor, descendant identity.ID) (bool, error)
}

// ---- M2: sources and conflicts ------------------------------------------

type SourceKind string

const (
	SourceGit    SourceKind = "git"
	SourceNative SourceKind = "native"
	SourceCMS    SourceKind = "cms"
)

type AuthorityMode string

const (
	AuthorityShared   AuthorityMode = "shared"
	AuthorityReadOnly AuthorityMode = "read_only"
)

// Source binds an external origin to an asset. Connection never implies write
// permission: WriteEnabled is an explicit grant.
type Source struct {
	ID                   identity.ID   `json:"id"`
	WorkspaceID          identity.ID   `json:"workspace_id"`
	AssetID              identity.ID   `json:"asset_id"`
	Kind                 SourceKind    `json:"kind"`
	Provider             string        `json:"provider"`
	ExternalAccount      string        `json:"external_account"`
	ExternalID           string        `json:"external_id"`
	Location             string        `json:"location"`
	Authority            AuthorityMode `json:"authority"`
	WriteEnabled         bool          `json:"write_enabled"`
	LastObservedHash     *string       `json:"last_observed_hash"`
	LastObservedAt       *time.Time    `json:"last_observed_at"`
	LastObservedToken    *string       `json:"last_observed_token"`
	LastSyncedRevisionID *identity.ID  `json:"last_synced_revision_id"`
	CreatedAt            time.Time     `json:"created_at"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

type ConflictStatus string

const (
	ConflictOpen        ConflictStatus = "open"
	ConflictResolved    ConflictStatus = "resolved"
	ConflictDismissed   ConflictStatus = "dismissed"
	ConflictUnmergeable ConflictStatus = "unmergeable"
)

// Conflict records divergence between a candidate revision and the revision
// that was head when the candidate arrived.
type Conflict struct {
	ID                   identity.ID    `json:"id"`
	WorkspaceID          identity.ID    `json:"workspace_id"`
	AssetID              identity.ID    `json:"asset_id"`
	BaseRevisionID       identity.ID    `json:"base_revision_id"`
	CandidateRevisionID  identity.ID    `json:"candidate_revision_id"`
	CompetingRevisionID  *identity.ID   `json:"competing_revision_id"`
	SourceID             *identity.ID   `json:"source_id"`
	Status               ConflictStatus `json:"status"`
	ResolutionRevisionID *identity.ID   `json:"resolution_revision_id"`
	DetectedAt           time.Time      `json:"detected_at"`
	ResolvedAt           *time.Time     `json:"resolved_at"`
}

type SourceRepository interface {
	Create(ctx context.Context, tx uow.Tx, s Source) error
	Get(ctx context.Context, tx uow.Tx, workspaceID, sourceID identity.ID) (Source, error) // tx may be nil
	ListByAsset(ctx context.Context, workspaceID, assetID identity.ID) ([]Source, error)
	// Update persists mutable fields (location, authority, write grant, observation cursor).
	Update(ctx context.Context, tx uow.Tx, s Source) error
	// FindByExternal / FindByLocation / FindByHash support ingestion identity matching.
	FindByExternal(ctx context.Context, tx uow.Tx, workspaceID identity.ID, kind SourceKind, provider, account, externalID string) (Source, bool, error)
	FindByLocation(ctx context.Context, tx uow.Tx, workspaceID identity.ID, kind SourceKind, provider, account, location string) (Source, bool, error)
	FindByHash(ctx context.Context, tx uow.Tx, workspaceID identity.ID, kind SourceKind, provider, account, hash string) ([]Source, error)
}

type ObservationOutcome string

const (
	ObsImported        ObservationOutcome = "imported"
	ObsRevisionCreated ObservationOutcome = "revision_created"
	ObsUnchanged       ObservationOutcome = "unchanged"
	ObsObservedOnly    ObservationOutcome = "observed_only"
	ObsUnparseable     ObservationOutcome = "unparseable"
	ObsStale           ObservationOutcome = "stale"
)

// Observation is an append-only record of one snapshot seen at a source.
type Observation struct {
	ID            identity.ID        `json:"id"`
	WorkspaceID   identity.ID        `json:"workspace_id"`
	SourceID      identity.ID        `json:"source_id"`
	AssetID       identity.ID        `json:"asset_id"`
	Token         string             `json:"observed_token"`
	SourceHash    string             `json:"source_hash"`
	Location      string             `json:"location,omitempty"`
	ParseStatus   string             `json:"parse_status"`
	Outcome       ObservationOutcome `json:"outcome"`
	RevisionID    *identity.ID       `json:"revision_id"`
	ParserVersion int                `json:"parser_version"`
	ObservedAt    time.Time          `json:"observed_at"`
	ReceivedAt    time.Time          `json:"received_at"`
	Details       json.RawMessage    `json:"details"`
	Payload       []byte             `json:"-"` // only for unparseable snapshots
}

type ObservationRepository interface {
	Create(ctx context.Context, tx uow.Tx, o Observation) error
	GetByToken(ctx context.Context, tx uow.Tx, workspaceID, sourceID identity.ID, token string) (Observation, bool, error)
	// List by ascending ID after afterID.
	List(ctx context.Context, workspaceID, sourceID identity.ID, afterID string, limit int) ([]Observation, error)
}

type ConflictRepository interface {
	Create(ctx context.Context, tx uow.Tx, c Conflict) error
	Get(ctx context.Context, workspaceID, conflictID identity.ID) (Conflict, error)
	// List returns conflicts by ascending ID after afterID; status "" means any.
	List(ctx context.Context, workspaceID, assetID identity.ID, status ConflictStatus, afterID string, limit int) ([]Conflict, error)
	// Resolve moves an OPEN conflict to resolved/dismissed; ErrConflictNotOpen otherwise.
	Resolve(ctx context.Context, tx uow.Tx, workspaceID, conflictID identity.ID, status ConflictStatus, resolutionRevisionID *identity.ID, now time.Time) error
}
