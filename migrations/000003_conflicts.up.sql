CREATE TABLE content_conflicts (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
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
    REFERENCES content_revisions(asset_id, id),
  FOREIGN KEY (asset_id, source_id)
    REFERENCES content_sources(asset_id, id),
  CHECK ((status = 'resolved') = (resolution_revision_id IS NOT NULL))
);
CREATE INDEX content_conflicts_open_idx
ON content_conflicts(asset_id, detected_at DESC) WHERE status = 'open';
CREATE INDEX content_conflicts_asset_idx ON content_conflicts(asset_id, id);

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
