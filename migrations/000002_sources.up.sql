CREATE TABLE content_sources (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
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
  UNIQUE (workspace_id, kind, provider, external_account, external_id),
  -- a read-only source can never hold a write grant
  CHECK (NOT (authority_mode = 'read_only' AND write_enabled))
);
CREATE INDEX content_sources_asset_idx ON content_sources(asset_id);
-- Lets other tables prove a source belongs to the same asset.
CREATE UNIQUE INDEX content_sources_asset_id_uq ON content_sources(asset_id, id);
