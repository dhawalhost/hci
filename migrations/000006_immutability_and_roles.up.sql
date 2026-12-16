-- Revision history is append-only at the database layer (spec invariant 2,
-- section 6 "Database hardening").

-- 1. Defensive triggers: block UPDATE/DELETE/TRUNCATE even for the table owner.
CREATE FUNCTION forbid_history_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% on % is forbidden: revision history is immutable', TG_OP, TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END $$;

CREATE TRIGGER content_revisions_immutable
BEFORE UPDATE OR DELETE ON content_revisions
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
CREATE TRIGGER content_revisions_no_truncate
BEFORE TRUNCATE ON content_revisions
FOR EACH STATEMENT EXECUTE FUNCTION forbid_history_mutation();

CREATE TRIGGER content_revision_parents_immutable
BEFORE UPDATE OR DELETE ON content_revision_parents
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
CREATE TRIGGER content_revision_parents_no_truncate
BEFORE TRUNCATE ON content_revision_parents
FOR EACH STATEMENT EXECUTE FUNCTION forbid_history_mutation();

-- 2. Least-privilege runtime role. Operators create a LOGIN user and
--    GRANT hci_runtime TO <that user>. The migration owner is separate.
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'hci_runtime') THEN
    CREATE ROLE hci_runtime NOLOGIN;
  END IF;
END $$;

GRANT USAGE ON SCHEMA public TO hci_runtime;
GRANT SELECT ON workspaces TO hci_runtime;
GRANT SELECT, INSERT, UPDATE ON content_assets TO hci_runtime;      -- no DELETE: soft delete only
GRANT SELECT, INSERT ON content_revisions TO hci_runtime;           -- immutable
GRANT SELECT, INSERT ON content_revision_parents TO hci_runtime;    -- immutable
GRANT SELECT, INSERT ON audit_events TO hci_runtime;                -- append-only
GRANT SELECT, INSERT, UPDATE, DELETE ON idempotency_records TO hci_runtime; -- expiry cleanup
