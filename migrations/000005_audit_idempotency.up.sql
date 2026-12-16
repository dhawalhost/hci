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
