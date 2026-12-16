# Content Identity & Revision Engine — Go Implementation Specification

**Version:** v0.2.0  
**Status:** Engineering specification  
**Locked decisions:** ULID identity · Hybrid source + canonical AST · Shared revision authority  
**Stack:** Go modular monolith · PostgreSQL · REST/OpenAPI · transactional outbox

## 1. Executive decision

Every logical content item receives a permanent ULID independent of its Git path, CMS post ID, slug, URL, or destination. Each revision is immutable and stores both the original representation and a normalized canonical document. Shared authority means multiple authorized sources can propose changes. Concurrent edits must remain separate branches until explicitly reconciled; the system must never silently apply last-write-wins.

### Non-goals
- CRDT or real-time collaborative editing.
- Automatic semantic merge of arbitrary rich-text.
- Universal bidirectional sync across all CMS products.
- Exactly-once delivery guarantees for third-party APIs.
- AI authoring or agent autonomy.
- Microservices, Kafka, Kubernetes, or Redis in the first PoC.

## 2. Normative invariants

1. Asset ULID never changes when title, slug, path, source, or destination changes.
2. Revisions and their parent edges are immutable.
3. Revision history is a DAG; initial revision has no parents, normal revision one parent, merge revision two or more.
4. Shared-authority sources submit changes against an explicit base revision.
5. Concurrent changes are siblings; neither silently overwrites the other.
6. Only an explicit merge operation may combine divergent histories.
7. Original source bytes and source metadata are preserved when available.
8. Unknown document constructs are preserved as opaque extensions or explicitly flagged; never silently discarded.
9. Canonical hashes are deterministic and versioned.
10. Every asset and dependent object is workspace-scoped.
11. Publication delivered revision advances only after confirmed or reconciled remote success.
12. Idempotent retries do not create duplicate logical operations.
13. Audit events record revision creation, merge, conflict resolution, authority changes and publication state changes.

## 3. Domain model

### 3.1 Asset

```go
type Asset struct {
    ID             ulid.ULID
    WorkspaceID    ulid.ULID
    Type           ContentType
    Title          string
    Slug           string
    Status         AssetStatus
    HeadRevisionID *ulid.ULID
    Version        int64 // optimistic concurrency
    CreatedAt      time.Time
    UpdatedAt      time.Time
}
```

Asset ID, workspace ID and creation time are immutable. `HeadRevisionID` is the selected canonical head, not the only known branch. Slug is mutable and may be unique within a workspace.

### 3.2 Revision DAG

```go
type Revision struct {
    ID                  ulid.ULID
    WorkspaceID         ulid.ULID
    AssetID             ulid.ULID
    Sequence            int64
    Parents             []ulid.ULID
    SchemaVersion       int
    CanonicalizationVer int
    Document            CanonicalDocument
    Original            OriginalRepresentation
    ContentHash         string
    SourceHash          *string
    CreatedBy           Actor
    Message             string
    CreatedAt           time.Time
}
```

`Sequence` is a per-asset display/order number, not a causal ordering guarantee. Causality is represented only by parent edges. Use a separate relational `content_revision_parents` table rather than relying on a JSON parent array.

### 3.3 Hybrid document representation

```go
type CanonicalDocument struct {
    SchemaVersion int
    Metadata      DocumentMetadata
    Blocks        []Block
    Extensions    []OpaqueExtension
}

type DocumentMetadata struct {
    Title       string
    Description string
    Slug        string
    Locale      string
    Tags        []string
}

type Block struct {
    ID         string
    Type       string
    Text       string
    Attributes json.RawMessage
    Children   []Block
}

type OpaqueExtension struct {
    Namespace string
    MediaType string
    Payload   json.RawMessage
}

type OriginalRepresentation struct {
    Format         SourceFormat
    RawBytes       []byte
    Frontmatter    json.RawMessage
    SourceMetadata json.RawMessage
}
```

Keep large media in object storage and store stable media references/checksums. Begin with a conservative Markdown/CommonMark subset and frontmatter. Do not attempt to model every CMS block in v0.2.

### 3.4 Source

```go
type Source struct {
    ID              ulid.ULID
    WorkspaceID     ulid.ULID
    AssetID         ulid.ULID
    Kind            SourceKind // git, native, cms
    Provider        string
    ExternalAccount string
    ExternalID      string
    Location        string
    Authority       AuthorityMode // shared, read_only
    WriteEnabled    bool
    LastObservedHash *string
    LastObservedAt  *time.Time
}
```

A connected source is not automatically allowed to write. Write permission is explicit. A source binding is identified by workspace, source kind/provider, external account and external ID. Location can change after a Git file move.

### 3.5 Conflict

```go
type Conflict struct {
    ID                   ulid.ULID
    WorkspaceID          ulid.ULID
    AssetID              ulid.ULID
    BaseRevisionID       ulid.ULID
    CandidateRevisionID  ulid.ULID
    CompetingRevisionID  *ulid.ULID
    SourceID             *ulid.ULID
    Status               ConflictStatus
    ResolutionRevisionID *ulid.ULID
    DetectedAt           time.Time
    ResolvedAt           *time.Time
}
```

A conflict records divergence. It is not merely an HTTP error. Preserve an unparseable remote snapshot as a source observation and mark it unmergeable.

### 3.6 Publication and operation

```go
type Publication struct {
    ID                  ulid.ULID
    WorkspaceID         ulid.ULID
    AssetID             ulid.ULID
    DestinationID       ulid.ULID
    RemoteContentID     string
    RemoteURL           string
    CanonicalURL        string
    DeliveredRevisionID *ulid.ULID
    RemoteVersionToken  string
    Status              PublicationStatus
}

type PublicationOperation struct {
    ID                ulid.ULID
    PublicationID     ulid.ULID
    DesiredRevisionID ulid.ULID
    Type              OperationType
    IdempotencyKey    string
    Status            OperationStatus
    AttemptCount      int
    NextAttemptAt     *time.Time
    LastError         string
}
```

One asset may have multiple publications. In the initial model, enforce one publication per asset/destination. Operation statuses: `queued`, `running`, `succeeded`, `retry_wait`, `needs_reconciliation`, `failed_terminal`, `cancelled`.

## 4. Shared authority semantics

Every content-changing command includes `base_revision_id`. Never infer the base from the current head when processing a stale editor/source update.

### Revision proposal algorithm

Within one transaction:

1. Lock the asset row (`SELECT ... FOR UPDATE`).
2. Verify workspace, actor, source and write grant.
3. Verify base revision belongs to the asset.
4. Compute source and canonical hashes.
5. Check idempotency key and request hash.
6. Allocate per-asset sequence.
7. Insert immutable revision and parent edge.
8. If base equals current head, advance head and increment asset version.
9. If base differs:
   - `allow_branch=false`: persist a conflict result and return typed conflict;
   - `allow_branch=true`: persist sibling revision and conflict/branch record; do not advance head.
10. Insert audit event and idempotency response.
11. Commit.

The API result is one of `head_advanced`, `branch_created`, or `conflict_detected`.

### Merge semantics

No automatic semantic merge in this milestone. A merge command must provide at least two parent revision IDs and the fully resolved document. Verify all parents belong to the same asset. Require `expected_head_revision_id`; if the head moved while merge was prepared, return `409 head_moved`. Create an immutable merge revision with all parents, then advance head transactionally.

### Concurrency

- Use asset row locking for per-asset sequence allocation and head transitions.
- Use optimistic `version` and ETag/If-Match for API clients.
- Missing precondition on dangerous mutations: `428 Precondition Required`.
- Stale precondition: `409 Conflict`.
- Never use last-write-wins for canonical content.

## 5. Canonicalization and hashing

Maintain separate hashes:

- `source_hash = SHA256(raw_source_bytes)`.
- `content_hash = SHA256("content-canonical:vN\n" + deterministic_canonical_json)`.

Canonical JSON includes semantic metadata, ordered blocks, attributes and canonical opaque extensions. Exclude timestamps, actor IDs, revision IDs, source paths, remote IDs and other volatile metadata. Version the canonicalization algorithm. Parser upgrades must not silently appear as author edits. Equal content hashes do not prove identical logical events; deduplicate only within a well-defined ingestion/idempotency context.

## 6. PostgreSQL migrations

Use append-only versioned migrations. The SQL below uses uppercase 26-character ULID strings for readability. Validate ULIDs in Go; normalize to uppercase. Benchmark before considering `BYTEA(16)` storage.

### 000001_core.up.sql

```sql
CREATE TABLE workspaces (
  id CHAR(26) PRIMARY KEY,
  name TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE content_assets (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  content_type TEXT NOT NULL,
  title TEXT NOT NULL,
  slug TEXT,
  status TEXT NOT NULL DEFAULT 'draft'
    CHECK (status IN ('draft','active','archived','deleted')),
  head_revision_id CHAR(26),
  version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at TIMESTAMPTZ,
  UNIQUE (workspace_id, id)
);

CREATE UNIQUE INDEX content_assets_slug_uq
ON content_assets(workspace_id, lower(slug))
WHERE slug IS NOT NULL AND deleted_at IS NULL;

CREATE TABLE content_revisions (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  asset_id CHAR(26) NOT NULL,
  sequence BIGINT NOT NULL CHECK (sequence > 0),
  schema_version INTEGER NOT NULL CHECK (schema_version > 0),
  canonicalization_version INTEGER NOT NULL CHECK (canonicalization_version > 0),
  document JSONB NOT NULL,
  original_format TEXT NOT NULL,
  original_raw BYTEA,
  original_frontmatter JSONB,
  original_metadata JSONB,
  source_hash CHAR(64),
  content_hash CHAR(64) NOT NULL,
  created_by_type TEXT NOT NULL,
  created_by_id TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, asset_id)
    REFERENCES content_assets(workspace_id, id),
  UNIQUE (asset_id, sequence),
  UNIQUE (asset_id, id)
);

CREATE TABLE content_revision_parents (
  workspace_id CHAR(26) NOT NULL,
  asset_id CHAR(26) NOT NULL,
  revision_id CHAR(26) NOT NULL,
  parent_id CHAR(26) NOT NULL,
  PRIMARY KEY (revision_id, parent_id),
  FOREIGN KEY (asset_id, revision_id)
    REFERENCES content_revisions(asset_id, id),
  FOREIGN KEY (asset_id, parent_id)
    REFERENCES content_revisions(asset_id, id),
  CHECK (revision_id <> parent_id)
);

ALTER TABLE content_assets
ADD CONSTRAINT content_assets_head_fk
FOREIGN KEY (id, head_revision_id)
REFERENCES content_revisions(asset_id, id)
DEFERRABLE INITIALLY DEFERRED;

CREATE INDEX content_revisions_asset_sequence_idx
ON content_revisions(asset_id, sequence DESC);
CREATE INDEX revision_parents_parent_idx
ON content_revision_parents(asset_id, parent_id);
```

### 000002_sources.up.sql

```sql
CREATE TABLE content_sources (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  asset_id CHAR(26) NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('git','native','cms')),
  provider TEXT NOT NULL,
  external_account TEXT NOT NULL,
  external_id TEXT NOT NULL,
  location TEXT,
  authority_mode TEXT NOT NULL CHECK (authority_mode IN ('shared','read_only')),
  write_enabled BOOLEAN NOT NULL DEFAULT FALSE,
  last_observed_hash CHAR(64),
  last_observed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, asset_id)
    REFERENCES content_assets(workspace_id, id),
  UNIQUE (workspace_id, kind, provider, external_account, external_id)
);
CREATE INDEX content_sources_asset_idx ON content_sources(asset_id);
```

### 000003_conflicts.up.sql

```sql
CREATE TABLE content_conflicts (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  asset_id CHAR(26) NOT NULL,
  base_revision_id CHAR(26) NOT NULL,
  candidate_revision_id CHAR(26) NOT NULL,
  competing_revision_id CHAR(26),
  source_id CHAR(26),
  status TEXT NOT NULL DEFAULT 'open'
    CHECK (status IN ('open','resolved','dismissed','unmergeable')),
  resolution_revision_id CHAR(26),
  detected_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  resolved_at TIMESTAMPTZ,
  FOREIGN KEY (workspace_id, asset_id)
    REFERENCES content_assets(workspace_id, id),
  FOREIGN KEY (asset_id, base_revision_id)
    REFERENCES content_revisions(asset_id, id),
  FOREIGN KEY (asset_id, candidate_revision_id)
    REFERENCES content_revisions(asset_id, id),
  FOREIGN KEY (asset_id, competing_revision_id)
    REFERENCES content_revisions(asset_id, id),
  FOREIGN KEY (asset_id, resolution_revision_id)
    REFERENCES content_revisions(asset_id, id)
);
CREATE INDEX content_conflicts_open_idx
ON content_conflicts(asset_id, detected_at DESC) WHERE status = 'open';

CREATE TABLE source_observations (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  source_id CHAR(26) NOT NULL REFERENCES content_sources(id),
  observed_token TEXT,
  source_hash CHAR(64),
  payload_ref TEXT,
  parse_status TEXT NOT NULL,
  observed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  details JSONB NOT NULL DEFAULT '{}'::jsonb
);
```

### 000004_publication.up.sql

```sql
CREATE TABLE destinations (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  kind TEXT NOT NULL,
  account_id TEXT NOT NULL,
  config_ref TEXT,
  capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, kind, account_id)
);

CREATE TABLE publications (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  asset_id CHAR(26) NOT NULL,
  destination_id CHAR(26) NOT NULL,
  remote_content_id TEXT,
  remote_url TEXT,
  canonical_url TEXT,
  delivered_revision_id CHAR(26),
  remote_version_token TEXT,
  status TEXT NOT NULL DEFAULT 'not_published'
    CHECK (status IN ('not_published','publishing','published','out_of_sync','failed','unknown')),
  last_verified_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, asset_id) REFERENCES content_assets(workspace_id, id),
  FOREIGN KEY (workspace_id, destination_id) REFERENCES destinations(workspace_id, id),
  FOREIGN KEY (asset_id, delivered_revision_id) REFERENCES content_revisions(asset_id, id),
  UNIQUE (asset_id, destination_id),
  UNIQUE (workspace_id, id)
);

CREATE TABLE publication_operations (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  publication_id CHAR(26) NOT NULL REFERENCES publications(id),
  operation_type TEXT NOT NULL CHECK (operation_type IN ('create','update','delete','reconcile')),
  desired_revision_id CHAR(26) NOT NULL REFERENCES content_revisions(id),
  idempotency_key TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'queued'
    CHECK (status IN ('queued','running','succeeded','retry_wait','needs_reconciliation','failed_terminal','cancelled')),
  attempt_count INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ,
  lease_owner TEXT,
  lease_expires_at TIMESTAMPTZ,
  last_error_code TEXT,
  last_error_message TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, idempotency_key)
);
CREATE INDEX publication_operations_claim_idx
ON publication_operations(status, next_attempt_at, created_at)
WHERE status IN ('queued','retry_wait');

CREATE TABLE outbox_events (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  aggregate_type TEXT NOT NULL,
  aggregate_id CHAR(26) NOT NULL,
  event_type TEXT NOT NULL,
  payload JSONB NOT NULL,
  available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  processed_at TIMESTAMPTZ,
  attempts INTEGER NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX outbox_unprocessed_idx ON outbox_events(available_at, created_at)
WHERE processed_at IS NULL;
```

### 000005_audit_idempotency.up.sql

```sql
CREATE TABLE audit_events (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  actor_type TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  action TEXT NOT NULL,
  resource_type TEXT NOT NULL,
  resource_id CHAR(26) NOT NULL,
  request_id TEXT,
  metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX audit_resource_idx
ON audit_events(workspace_id, resource_type, resource_id, created_at DESC);

CREATE TABLE idempotency_records (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  actor_id TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  request_hash CHAR(64) NOT NULL,
  response_status INTEGER,
  response_body JSONB,
  resource_id CHAR(26),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at TIMESTAMPTZ NOT NULL,
  UNIQUE (workspace_id, actor_id, idempotency_key)
);
```

### Database hardening

- Runtime role must not have UPDATE/DELETE on `content_revisions` or `content_revision_parents`; optionally add a defensive trigger.
- Do not cascade-delete revision history.
- Use UTC `TIMESTAMPTZ`.
- Use migration owner separate from runtime role.
- The head FK ensures the head belongs to the asset; application transaction still validates it.
- PostgreSQL `CHAR(26)` is space-padded. Normalize ULIDs uppercase. Consider `BYTEA(16)` or a custom domain if strict storage semantics are desired.
- Parent FKs do not prove acyclicity. Service validation/recursive query must protect DAG semantics.

## 7. Go project structure

```text
cmd/api/main.go
cmd/worker/main.go
internal/
  identity/
  content/
  source/
  conflict/
  publication/
  destination/ownedblog/
  destination/devto/
  syncengine/
  audit/
  idempotency/
  persistence/postgres/
  transport/http/handlers/
  worker/
api/openapi.yaml
migrations/
```

Dependency direction: HTTP transport -> application services -> domain. Persistence adapters implement repository ports. Domain packages must not import HTTP or SQL driver packages.

## 8. Domain interfaces

```go
type AssetRepository interface {
    Get(ctx context.Context, workspaceID, assetID identity.ID) (Asset, error)
    GetForUpdate(ctx context.Context, tx Tx, workspaceID, assetID identity.ID) (Asset, error)
    Create(ctx context.Context, tx Tx, asset Asset) error
    UpdateHead(ctx context.Context, tx Tx, assetID identity.ID,
        expectedVersion int64, revisionID identity.ID) error
}

type RevisionRepository interface {
    Create(ctx context.Context, tx Tx, revision Revision) error
    AddParents(ctx context.Context, tx Tx, revisionID identity.ID, parents []identity.ID) error
    Get(ctx context.Context, workspaceID, assetID, revisionID identity.ID) (Revision, error)
    List(ctx context.Context, workspaceID, assetID identity.ID, cursor string, limit int) ([]Revision, string, error)
    FindByContentHash(ctx context.Context, assetID identity.ID, hash string, version int) (Revision, error)
    IsAncestor(ctx context.Context, assetID, ancestor, descendant identity.ID) (bool, error)
}

type SourceRepository interface {
    Create(ctx context.Context, tx Tx, source Source) error
    Get(ctx context.Context, workspaceID, sourceID identity.ID) (Source, error)
    FindByExternalIdentity(ctx context.Context, workspaceID identity.ID, key SourceExternalKey) (Source, error)
}

type ConflictRepository interface {
    Create(ctx context.Context, tx Tx, conflict Conflict) error
    Get(ctx context.Context, workspaceID, conflictID identity.ID) (Conflict, error)
    ListOpen(ctx context.Context, workspaceID, assetID identity.ID, cursor string, limit int) ([]Conflict, string, error)
    Resolve(ctx context.Context, tx Tx, conflictID, resolutionRevisionID identity.ID) error
}

type UnitOfWork interface {
    WithinTransaction(ctx context.Context, fn func(context.Context, Tx) error) error
}

type ContentService interface {
    CreateAsset(ctx context.Context, cmd CreateAssetCommand) (Asset, Revision, error)
    GetAsset(ctx context.Context, workspaceID, assetID identity.ID) (Asset, error)
    CreateRevision(ctx context.Context, cmd CreateRevisionCommand) (RevisionResult, error)
    CreateMergeRevision(ctx context.Context, cmd CreateMergeRevisionCommand) (RevisionResult, error)
    ListRevisions(ctx context.Context, workspaceID, assetID identity.ID, page PageRequest) (Page[Revision], error)
}

type DestinationAdapter interface {
    Capabilities(ctx context.Context) (DestinationCapabilities, error)
    Create(ctx context.Context, request PublishRequest) (RemotePublication, error)
    Update(ctx context.Context, request UpdateRequest) (RemotePublication, error)
    Get(ctx context.Context, remoteID string) (RemotePublication, error)
    FindByIdempotencyReference(ctx context.Context, ref string) (RemotePublication, bool, error)
}
```

Use a concrete transaction wrapper behind `Tx`; do not leak `*sql.Tx` into domain packages. Inject ULID clock/entropy for deterministic tests.

## 9. Application commands and validation

```go
type CreateRevisionCommand struct {
    WorkspaceID identity.ID
    AssetID identity.ID
    SourceID *identity.ID
    Actor Actor
    BaseRevisionID identity.ID
    AllowBranch bool
    Original OriginalRepresentation
    Document CanonicalDocument
    Message string
    IdempotencyKey string
}

type CreateMergeRevisionCommand struct {
    WorkspaceID identity.ID
    AssetID identity.ID
    Actor Actor
    ParentRevisionIDs []identity.ID
    ExpectedHeadID identity.ID
    Original OriginalRepresentation
    Document CanonicalDocument
    Message string
    IdempotencyKey string
}
```

Validate non-empty bounded title, supported schema, unique block IDs, maximum AST depth and block count, raw payload size, opaque payload size, valid same-asset parents, no duplicate parents, merge parent count >= 2, actor/source write grant, source not read-only, and base revision existence. Workspace, actor and permissions come from authenticated server context, never trusted request JSON.

## 10. REST API contract

Base path `/v1`. ULID IDs. RFC3339 UTC timestamps. All routes authenticated and workspace-authorized.

### Endpoints

| Method | Path | Purpose |
|---|---|---|
| POST | `/assets` | Create asset + initial revision |
| GET | `/assets/{assetID}` | Read asset/head |
| PATCH | `/assets/{assetID}` | Update metadata |
| GET | `/assets/{assetID}/revisions` | List DAG nodes |
| GET | `/assets/{assetID}/revisions/{revisionID}` | Read immutable revision |
| POST | `/assets/{assetID}/revisions` | Propose revision |
| POST | `/assets/{assetID}/merges` | Explicit merge |
| GET/POST | `/assets/{assetID}/sources` | List/register sources |
| PATCH | `/sources/{sourceID}` | Update source location/config |
| POST | `/sources/{sourceID}/ingestions` | Submit source snapshot |
| GET | `/assets/{assetID}/conflicts` | List conflicts |
| POST | `/conflicts/{conflictID}/resolutions` | Resolve conflict |
| GET/POST | `/assets/{assetID}/publications` | List/create publication |
| POST | `/publications/{publicationID}/operations` | Enqueue publish/update/reconcile |
| GET | `/operations/{operationID}` | Operation status |

### Common error envelope

```json
{
  "error": {
    "code": "revision_base_stale",
    "message": "The supplied base revision is not the current head.",
    "details": { "current_head_revision_id": "01J..." }
  },
  "request_id": "req_..."
}
```

Stable error codes include `asset_not_found`, `source_not_found`, `revision_not_found`, `revision_base_stale`, `head_moved`, `revision_parent_invalid`, `revision_cycle_detected`, `source_read_only`, `source_write_not_granted`, `document_schema_unsupported`, `document_conversion_loss`, `idempotency_key_reused`, `destination_capability_unsupported`, `remote_outcome_unknown`, `rate_limited`, and `internal_error`.

### POST /v1/assets

Headers: Authorization, Idempotency-Key.

```json
{
  "content_type": "article",
  "title": "Understanding Go Concurrency",
  "slug": "understanding-go-concurrency",
  "initial_source": { "format": "markdown", "raw": "# Understanding Go Concurrency\n..." },
  "document": {
    "schema_version": 1,
    "metadata": { "title": "Understanding Go Concurrency", "locale": "en-IN", "tags": ["golang"] },
    "blocks": []
  },
  "message": "Initial import"
}
```

Return `201` with asset, initial revision, `head_advanced` result and request ID.

### POST /v1/assets/{assetID}/revisions

Headers: Idempotency-Key; use If-Match where available.

```json
{
  "base_revision_id": "01J...",
  "allow_branch": true,
  "source_id": "01J...",
  "message": "Add cancellation example",
  "original": { "format": "markdown", "raw": "..." },
  "document": { "schema_version": 1, "metadata": {}, "blocks": [] }
}
```

Return `201` for head advance or branch creation. Return `409` for stale base when branching is disallowed. Return `422` for invalid document/source authority and `403` for missing write permission.

### POST /v1/assets/{assetID}/merges

```json
{
  "parent_revision_ids": ["01J...", "01J..."],
  "expected_head_revision_id": "01J...",
  "message": "Merge editor and Git changes",
  "document": { "schema_version": 1, "metadata": {}, "blocks": [] }
}
```

Return `201` on merge, `409 head_moved` if expected head changed.

### ETag

`GET /assets/{id}` returns `ETag: "asset-v{version}-head-{revisionULID}"`. Require `If-Match` or explicit base revision for mutations where stale writes are dangerous. Missing precondition: `428`; stale: `409`.

## 11. OpenAPI starter

Maintain the full contract in `api/openapi.yaml`; generate/validate with an OpenAPI 3.1 validator. Minimal starter:

```yaml
openapi: 3.1.0
info:
  title: Content Identity API
  version: 1.0.0
servers:
  - url: /v1
security:
  - bearerAuth: []
paths:
  /assets:
    post:
      operationId: createAsset
      parameters:
        - in: header
          name: Idempotency-Key
          required: true
          schema: { type: string, minLength: 8, maxLength: 128 }
      requestBody:
        required: true
        content:
          application/json:
            schema: { $ref: '#/components/schemas/CreateAssetRequest' }
      responses:
        '201': { description: Asset and initial revision created }
        '409': { description: Idempotency or slug conflict }
        '422': { description: Invalid content }
  /assets/{assetID}/revisions:
    post:
      operationId: proposeRevision
      parameters:
        - in: path
          name: assetID
          required: true
          schema:
            type: string
            pattern: '^[0-9A-HJKMNP-TV-Z]{26}$'
        - in: header
          name: Idempotency-Key
          required: true
          schema: { type: string }
      requestBody:
        required: true
        content:
          application/json:
            schema: { $ref: '#/components/schemas/ProposeRevisionRequest' }
      responses:
        '201': { description: Head advanced or branch created }
        '409': { description: Stale base or head conflict }
        '422': { description: Invalid revision }
components:
  securitySchemes:
    bearerAuth:
      type: http
      scheme: bearer
  schemas:
    CreateAssetRequest:
      type: object
      required: [content_type, title, document]
      properties:
        content_type: { type: string }
        title: { type: string, minLength: 1, maxLength: 300 }
        slug: { type: [string, 'null'] }
        initial_source: { type: [object, 'null'] }
        document: { $ref: '#/components/schemas/CanonicalDocument' }
    ProposeRevisionRequest:
      type: object
      required: [base_revision_id, allow_branch, document]
      properties:
        base_revision_id: { type: string }
        allow_branch: { type: boolean }
        source_id: { type: [string, 'null'] }
        message: { type: string, maxLength: 1000 }
        document: { $ref: '#/components/schemas/CanonicalDocument' }
    CanonicalDocument:
      type: object
      required: [schema_version, metadata, blocks]
      properties:
        schema_version: { type: integer, minimum: 1 }
        metadata: { type: object }
        blocks: { type: array, items: { type: object } }
```

This is a starter, not a complete published API specification. Expand schemas, pagination, auth scopes and all error responses before SDK generation.

## 12. Transaction boundaries and reliability

### Create asset
One transaction inserts asset, initial revision, parentless graph node, optional source binding, head pointer, audit event and idempotency response. Any failure rolls back all writes.

### Idempotency
Same workspace + actor + key + same request hash replays original response. Same key with a different request hash returns `409 idempotency_key_reused`. Retain records at least 24 hours for synchronous commands; publication operation keys should be retained longer.

### Outbox
Insert publication operation and outbox event in the same DB transaction. Worker claims using `FOR UPDATE SKIP LOCKED`, leases job, commits claim, then performs HTTP outside the transaction. On confirmed success, update remote ID/URL and delivered revision transactionally. On timeout after request may have been sent, set `needs_reconciliation`; do not blindly create again.

Retry classification:
- 429: respect Retry-After.
- 5xx: bounded exponential backoff with jitter.
- definite pre-send network failure: retry.
- ambiguous timeout: reconcile.
- validation 4xx: terminal.
- expired credentials: pause/re-authenticate.
- unsupported remote edit: capability limitation.

## 13. Security and operations

- Resolve workspace and actor from authentication, not JSON.
- Authorize every asset/source/revision/publication operation.
- Store secret-manager references, never provider tokens in ordinary tables.
- Encrypt raw sensitive source payloads and redact credentials from logs.
- Bound request bytes, AST depth, block count and opaque payload size.
- Protect remote URL ingestion against SSRF.
- Validate webhook signatures and replay windows.
- Rate-limit ingestion and publication.
- Trace request ID through API, outbox and worker.
- Audit authority changes and source write grants.
- Use soft deletion; preserve revision history.
- Do not log article bodies by default.

## 14. Test plan

Run PostgreSQL integration tests against real PostgreSQL, not only mocks. Use unit, repository integration, API integration, property-based, concurrency and fault-injection tests.

### Unit tests
- ULID strict parse/format/round-trip; injected clock and entropy.
- Deterministic canonical JSON and hash.
- Source hash changes on raw-byte changes.
- Canonical hash changes on semantic changes.
- Canonicalization version domain separation.
- Volatile metadata excluded from content hash.
- Unknown extensions survive round-trip.
- Duplicate block IDs, excessive nesting and unsupported schema rejected.
- Revision parent count and graph rules validated.

### PostgreSQL integration tests
- Asset + initial revision atomicity and rollback.
- Runtime DB role cannot update/delete revisions or parent edges.
- Head and parent FKs reject cross-asset references.
- Unique per-asset sequence.
- Unique external source identity.
- Unique asset/destination publication.
- Workspace constraints prevent cross-tenant references.
- Outbox and operation commit atomically.
- Soft delete preserves revision history.

### Concurrency tests
Use independent DB connections and goroutines:
1. Two proposals from same head: one advances, other branches or conflicts; neither overwrites.
2. Concurrent sequence allocation: no duplicates.
3. Same idempotency key concurrently: one logical revision/operation.
4. Head moves during merge: stale merge returns `head_moved`.
5. Source observation race: stale token cannot overwrite newer observation.
6. Cross-workspace requests cannot read or mutate another tenant's data.

Run `go test -race ./...` and randomized stress tests.

### API tests
- Create/read asset and initial revision.
- Missing idempotency key rejected.
- Same key/same payload replays response.
- Same key/different payload returns conflict.
- Missing base rejected.
- Stale base with branch disabled returns typed conflict.
- Stale base with branch enabled creates sibling and conflict.
- Read-only source cannot write.
- Merge validates parents and expected head.
- Pagination is stable and workspace-scoped.
- ETag/If-Match, 428 and 409 behavior.
- Stable error envelope and request ID.

### Property-based tests
Generate random acyclic DAGs and verify ancestry transitivity, no cycles, correct sibling behavior, merge parent preservation and terminating traversal. Generate canonical documents and verify deterministic serialization/hash and opaque extension round-trips.

### Fault injection
Simulate worker crash before send, after send/before response, remote success/local DB failure, duplicate outbox delivery, lease expiry, 429, 5xx, invalid credentials, missing remote ID and failed reconciliation. No operation may disappear silently; ambiguous outcomes must be reconciled or surfaced for manual recovery.

### End-to-end acceptance
**A. Git move:** import a file, rename path, re-ingest; same asset ID, changed source location, no duplicate asset.

**B. Shared edits:** R1 is common base; source A creates R2A; source B submits R2B from R1; R2B becomes sibling/conflict; explicit merge R3 has both parents and becomes head. All history remains queryable.

**C. Preservation:** import Markdown with frontmatter and unsupported embedded block; supported structures normalize, unsupported payload remains preserved or conversion is explicitly flagged.

**D. Destination drift:** publish R3, alter remote representation, reconcile; publication becomes out-of-sync and observation/conflict is recorded.

**E. Ambiguous outcome:** fake destination commits create but drops response; worker marks unknown; reconciler finds remote object; no duplicate is created; delivered revision advances only after confirmation.

## 15. Initial performance targets

These are PoC measurements, not production SLAs.

| Operation | Initial target |
|---|---:|
| Create asset + initial revision | p95 < 150 ms, excluding external I/O |
| Read asset + head | p95 < 50 ms |
| Create revision | p95 < 150 ms for <= 1 MB document |
| List 50 revisions | p95 < 100 ms |
| Ancestor query at 1,000 revisions | p95 < 250 ms |

Benchmark representative documents. Do not add Redis or optimize ULID storage before measuring.

## 16. Delivery milestones

### M0 — Foundation
Go module, config, logging, request IDs, PostgreSQL pool, migrations, health/readiness, CI (`go test`, `go vet`, `staticcheck`, race job).

### M1 — Content Core
ULID identity, assets, immutable revisions, hybrid document, deterministic hash, repositories, create/read/list APIs, rollback/idempotency/tenant tests.

**Done:** M1 tests pass; runtime DB role cannot mutate revision history.

### M2 — Shared authority
Multiple writable sources, explicit base revisions, sibling branches, conflicts, explicit multi-parent merge, ancestry queries.

**Done:** concurrent changes never silently overwrite and merged lineage is queryable.

### M3 — Git ingestion
Repository/source registration, Markdown/frontmatter parser, commit/path tracking, rename detection, observation cursor, idempotent re-ingestion.

**Done:** rename preserves asset identity; repeat ingestion does not create duplicate revisions.

### M4 — Owned blog
Publication model, owned-blog adapter, outbox worker, read-after-write verification.

### M5 — DEV.to experiment
Provider adapter, capability declaration, retry classification, ambiguous-outcome reconciliation and fault tests.

## 17. Risks to validate

1. Canonical AST may be too complex for common developer content.
2. Shared authority increases conflict UX and support complexity.
3. Git rename detection can be ambiguous; uncertain identity matches need user resolution.
4. Some CMS blocks cannot be losslessly normalized.
5. DAG lineage does not itself solve semantic merge.
6. Destinations may lack stable lookup/version APIs.
7. Equal hashes do not necessarily mean identical revision events.
8. A head-selection policy must remain explicit; newest-arriving revision is not automatically the correct head.

## 18. First coding-agent task

Implement **M0 and M1 only**:

> Create the Go module, PostgreSQL migrations for workspaces/assets/revisions/parent edges, ULID identity package, hybrid canonical document types, deterministic versioned hashing, repositories, and `POST /v1/assets`, `GET /v1/assets/{id}`, `GET /v1/assets/{id}/revisions`, `GET /v1/assets/{id}/revisions/{revisionID}`. Enforce revision immutability at the database permission layer. Add unit, PostgreSQL integration, API, idempotency, rollback and tenant-isolation tests. Do not implement Git, publishing, UI, AI, or automatic merge. Include README setup/migration/test commands. Document ambiguities instead of silently changing the model.

After M1 review, implement M2 shared authority and explicit merge semantics as a separate task.

## 19. Critical proof

The first meaningful demonstration is not merely storing revisions. It is preserving causality:

- one asset;
- two independently writable sources;
- one common base revision;
- two concurrent child revisions;
- one explicit merge revision with both parents;
- no lost history;
- deterministic hashes;
- auditable decisions.

If this works, the foundation is credible enough to proceed to Git ingestion and publishing.
