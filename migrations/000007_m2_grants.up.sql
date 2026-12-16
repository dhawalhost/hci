GRANT SELECT, INSERT, UPDATE ON content_sources TO hci_runtime;     -- no DELETE: history keeps provenance
GRANT SELECT, INSERT, UPDATE ON content_conflicts TO hci_runtime;   -- status transitions only; no DELETE
GRANT SELECT, INSERT ON source_observations TO hci_runtime;         -- append-only (used from M3)

-- Conflict records are never deleted, and only the resolution columns may change.
CREATE FUNCTION restrict_conflict_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF (NEW.id, NEW.workspace_id, NEW.asset_id, NEW.base_revision_id, NEW.candidate_revision_id,
      NEW.competing_revision_id, NEW.source_id, NEW.detected_at)
     IS DISTINCT FROM
     (OLD.id, OLD.workspace_id, OLD.asset_id, OLD.base_revision_id, OLD.candidate_revision_id,
      OLD.competing_revision_id, OLD.source_id, OLD.detected_at) THEN
    RAISE EXCEPTION 'conflict identity columns are immutable' USING ERRCODE = 'restrict_violation';
  END IF;
  IF OLD.status <> 'open' AND NEW.status IS DISTINCT FROM OLD.status THEN
    RAISE EXCEPTION 'conflict already %', OLD.status USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER content_conflicts_guard
BEFORE UPDATE ON content_conflicts
FOR EACH ROW EXECUTE FUNCTION restrict_conflict_update();
CREATE TRIGGER content_conflicts_no_delete
BEFORE DELETE ON content_conflicts
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
