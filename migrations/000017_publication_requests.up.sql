-- An agent asks; a person decides. A request pins the exact revision.
CREATE TABLE publication_requests (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  asset_id CHAR(26) NOT NULL,
  revision_id CHAR(26) NOT NULL,
  destination_id CHAR(26) NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  requested_by_type TEXT NOT NULL,
  requested_by_id TEXT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending','approved','rejected','superseded')),
  decided_by_type TEXT,
  decided_by_id TEXT,
  decided_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL,
  FOREIGN KEY (workspace_id, asset_id) REFERENCES content_assets (workspace_id, id),
  FOREIGN KEY (asset_id, revision_id) REFERENCES content_revisions (asset_id, id),
  FOREIGN KEY (workspace_id, destination_id) REFERENCES destinations (workspace_id, id)
);
CREATE UNIQUE INDEX publication_requests_pending_uq ON publication_requests (workspace_id, asset_id, destination_id)
  WHERE status = 'pending';
CREATE INDEX publication_requests_asset_idx ON publication_requests (workspace_id, asset_id, created_at DESC);
GRANT SELECT, INSERT ON publication_requests TO hci_runtime;
-- What was asked for never changes; only the decision does.
GRANT UPDATE (status, decided_by_type, decided_by_id, decided_at) ON publication_requests TO hci_runtime;
