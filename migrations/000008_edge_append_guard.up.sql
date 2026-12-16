-- A parent edge may only be added in the same transaction that created its
-- revision. Together with "parents must already exist", this makes cycles
-- impossible by construction and stops later rewiring of a revision's ancestry
-- (invariants 2 and 3; FKs alone cannot prove acyclicity).
CREATE FUNCTION require_edge_with_new_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  rev_xmin bigint;
BEGIN
  SELECT xmin::text::bigint INTO rev_xmin FROM content_revisions WHERE id = NEW.revision_id;
  IF rev_xmin IS NULL OR rev_xmin <> (txid_current() & 4294967295) THEN
    RAISE EXCEPTION 'parent edges may only be added when the revision is created'
      USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER content_revision_parents_append_guard
BEFORE INSERT ON content_revision_parents
FOR EACH ROW EXECUTE FUNCTION require_edge_with_new_revision();
