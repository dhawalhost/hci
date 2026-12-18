-- Plugins: separate web services the owner installs. A plugin is workspace
-- scoped and does nothing until the owner approves the scopes it asked for.
CREATE TABLE plugins (
  id CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  base_url TEXT NOT NULL,
  manifest JSONB NOT NULL,
  -- What the manifest asks for now, and what the owner allowed. Approved never
  -- grows on its own: a manifest that asks for more waits for the owner again.
  requested_scopes TEXT[] NOT NULL DEFAULT '{}',
  approved_scopes TEXT[] NOT NULL DEFAULT '{}',
  status TEXT NOT NULL CHECK (status IN ('pending','enabled','disabled')),
  destination_kind TEXT,
  -- Reference to the signing secret in the secret store, never the secret.
  secret_ref TEXT,
  installed_by_type TEXT NOT NULL,
  installed_by_id TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, name),
  UNIQUE (workspace_id, destination_kind)
);
GRANT SELECT, INSERT, DELETE ON plugins TO hci_runtime;
GRANT UPDATE (version, manifest, requested_scopes, approved_scopes, status, destination_kind, secret_ref, updated_at)
  ON plugins TO hci_runtime;
