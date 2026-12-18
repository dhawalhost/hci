-- Events for plugins. A delivery is one signed POST of one event to one plugin.
-- Its id is the Idempotency-Key and stays the same across every retry.
CREATE TABLE webhook_deliveries (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  plugin_id CHAR(26) NOT NULL,
  -- The outbox event this came from. One event reaches a plugin once, even if
  -- the outbox hands it over again.
  event_id CHAR(26) NOT NULL,
  event TEXT NOT NULL,
  -- Identifiers and hashes only; never article text or subscriber addresses.
  payload JSONB NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending','delivered','failed','cancelled')),
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ NOT NULL,
  last_status INTEGER,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL,
  finished_at TIMESTAMPTZ,
  FOREIGN KEY (workspace_id, plugin_id) REFERENCES plugins (workspace_id, id) ON DELETE CASCADE,
  UNIQUE (plugin_id, event_id)
);
CREATE INDEX webhook_deliveries_due_idx ON webhook_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX webhook_deliveries_plugin_idx ON webhook_deliveries (plugin_id, created_at DESC);
GRANT SELECT, INSERT ON webhook_deliveries TO hci_runtime;
GRANT UPDATE (status, attempts, next_attempt_at, last_status, last_error, finished_at) ON webhook_deliveries TO hci_runtime;

-- Every new revision tells the outbox, whichever path created it (editor, API,
-- agent, Git push, merge). The revision's own id is the event id, so it is
-- recorded once. The payload names the revision; it does not contain it.
CREATE FUNCTION announce_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO outbox_events (id, workspace_id, aggregate_type, aggregate_id, event_type, payload, available_at, created_at)
  VALUES (NEW.id, NEW.workspace_id, 'revision', NEW.id, 'revision.created',
          jsonb_build_object('asset_id', NEW.asset_id, 'revision_id', NEW.id, 'sequence', NEW.sequence,
                             'content_hash', NEW.content_hash),
          NEW.created_at, NEW.created_at);
  RETURN NEW;
END $$;
CREATE TRIGGER content_revisions_announce AFTER INSERT ON content_revisions
FOR EACH ROW EXECUTE FUNCTION announce_revision();
