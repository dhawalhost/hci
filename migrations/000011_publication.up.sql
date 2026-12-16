-- M4: publication model, operations (work queue) and transactional outbox.
CREATE TABLE destinations (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  kind TEXT NOT NULL,
  account_id TEXT NOT NULL,
  config_ref TEXT,            -- secret-manager reference only, never a credential
  capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  UNIQUE (workspace_id, kind, account_id)
);

CREATE TABLE publications (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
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
  last_observation JSONB,     -- last drift/verification observation, for operators
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, asset_id) REFERENCES content_assets(workspace_id, id),
  FOREIGN KEY (workspace_id, destination_id) REFERENCES destinations(workspace_id, id),
  FOREIGN KEY (asset_id, delivered_revision_id) REFERENCES content_revisions(asset_id, id),
  UNIQUE (asset_id, destination_id),
  UNIQUE (workspace_id, id),
  -- a delivered revision implies a remote object
  CHECK (delivered_revision_id IS NULL OR remote_content_id IS NOT NULL)
);

CREATE TABLE publication_operations (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  publication_id CHAR(26) NOT NULL,
  asset_id CHAR(26) NOT NULL,
  operation_type TEXT NOT NULL CHECK (operation_type IN ('create','update','delete','reconcile')),
  desired_revision_id CHAR(26) NOT NULL,
  overwrite_remote BOOLEAN NOT NULL DEFAULT FALSE,
  idempotency_key TEXT NOT NULL,
  request_hash CHAR(64) NOT NULL,
  status TEXT NOT NULL DEFAULT 'queued'
    CHECK (status IN ('queued','running','succeeded','retry_wait','needs_reconciliation','failed_terminal','cancelled')),
  attempt_count INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
  next_attempt_at TIMESTAMPTZ,
  lease_owner TEXT,
  lease_expires_at TIMESTAMPTZ,
  last_error_code TEXT,
  last_error_message TEXT,
  actor_type TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  request_id TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, publication_id) REFERENCES publications(workspace_id, id),
  FOREIGN KEY (asset_id, desired_revision_id) REFERENCES content_revisions(asset_id, id),
  UNIQUE (workspace_id, idempotency_key),
  UNIQUE (workspace_id, id)
);
-- At most one in-flight operation per publication: operations never race each other.
CREATE UNIQUE INDEX publication_operations_active_uq ON publication_operations(publication_id)
  WHERE status IN ('queued','running','retry_wait','needs_reconciliation');
CREATE INDEX publication_operations_claim_idx ON publication_operations(next_attempt_at, created_at)
  WHERE status IN ('queued','retry_wait','needs_reconciliation');
CREATE INDEX publication_operations_lease_idx ON publication_operations(lease_expires_at)
  WHERE status = 'running';

CREATE TABLE outbox_events (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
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
CREATE INDEX outbox_unprocessed_idx ON outbox_events(available_at, created_at) WHERE processed_at IS NULL;

-- Operation identity never changes; finished operations are final.
CREATE FUNCTION restrict_operation_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF (NEW.id, NEW.workspace_id, NEW.publication_id, NEW.asset_id, NEW.operation_type, NEW.desired_revision_id,
      NEW.overwrite_remote, NEW.idempotency_key, NEW.request_hash, NEW.actor_type, NEW.actor_id, NEW.created_at)
     IS DISTINCT FROM
     (OLD.id, OLD.workspace_id, OLD.publication_id, OLD.asset_id, OLD.operation_type, OLD.desired_revision_id,
      OLD.overwrite_remote, OLD.idempotency_key, OLD.request_hash, OLD.actor_type, OLD.actor_id, OLD.created_at) THEN
    RAISE EXCEPTION 'publication operation identity columns are immutable' USING ERRCODE = 'restrict_violation';
  END IF;
  IF OLD.status IN ('succeeded','failed_terminal','cancelled') THEN
    RAISE EXCEPTION 'operation already %', OLD.status USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER publication_operations_guard BEFORE UPDATE ON publication_operations
FOR EACH ROW EXECUTE FUNCTION restrict_operation_update();
CREATE TRIGGER publication_operations_no_delete BEFORE DELETE ON publication_operations
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
CREATE TRIGGER publications_no_delete BEFORE DELETE ON publications
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
CREATE TRIGGER destinations_no_delete BEFORE DELETE ON destinations
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
CREATE TRIGGER outbox_events_no_delete BEFORE DELETE ON outbox_events
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();

GRANT SELECT, INSERT ON destinations TO hci_runtime;
GRANT SELECT, INSERT, UPDATE ON publications TO hci_runtime;
GRANT SELECT, INSERT, UPDATE ON publication_operations TO hci_runtime;
GRANT SELECT, INSERT ON outbox_events TO hci_runtime;
GRANT UPDATE (processed_at, attempts, available_at) ON outbox_events TO hci_runtime;
