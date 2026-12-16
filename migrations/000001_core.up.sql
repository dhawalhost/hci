-- ULIDs are stored as 26-char uppercase Crockford base32 (spec section 6).
-- The CHECKs reject lowercase/padded values so equality semantics stay exact.

CREATE TABLE workspaces (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE content_assets (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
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
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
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

-- Deviation from the spec text: workspace_id is also constrained here so a
-- parent edge cannot reference another tenant's asset.
CREATE TABLE content_revision_parents (
  workspace_id CHAR(26) NOT NULL,
  asset_id CHAR(26) NOT NULL,
  revision_id CHAR(26) NOT NULL,
  parent_id CHAR(26) NOT NULL,
  PRIMARY KEY (revision_id, parent_id),
  FOREIGN KEY (workspace_id, asset_id)
    REFERENCES content_assets(workspace_id, id),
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
