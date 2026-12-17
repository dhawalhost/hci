-- M6: draft deliveries and a requested canonical URL.
ALTER TABLE publications
  ADD COLUMN draft BOOLEAN NOT NULL DEFAULT FALSE,           -- the remote object exists and is not public
  ADD COLUMN requested_canonical_url TEXT;                   -- fixed when the publication is created
ALTER TABLE publications DROP CONSTRAINT publications_status_check;
ALTER TABLE publications ADD CONSTRAINT publications_status_check
  CHECK (status IN ('not_published','publishing','draft','published','out_of_sync','failed','unknown'));

ALTER TABLE publication_operations ADD COLUMN draft BOOLEAN NOT NULL DEFAULT FALSE;

CREATE OR REPLACE FUNCTION restrict_operation_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF (NEW.id, NEW.workspace_id, NEW.publication_id, NEW.asset_id, NEW.operation_type, NEW.desired_revision_id,
      NEW.overwrite_remote, NEW.draft, NEW.idempotency_key, NEW.request_hash, NEW.actor_type, NEW.actor_id, NEW.created_at)
     IS DISTINCT FROM
     (OLD.id, OLD.workspace_id, OLD.publication_id, OLD.asset_id, OLD.operation_type, OLD.desired_revision_id,
      OLD.overwrite_remote, OLD.draft, OLD.idempotency_key, OLD.request_hash, OLD.actor_type, OLD.actor_id, OLD.created_at) THEN
    RAISE EXCEPTION 'publication operation identity columns are immutable' USING ERRCODE = 'restrict_violation';
  END IF;
  IF OLD.status IN ('succeeded','failed_terminal','cancelled') THEN
    RAISE EXCEPTION 'operation already %', OLD.status USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END $$;
