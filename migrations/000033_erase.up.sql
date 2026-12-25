-- Deleting a post for good. History still never changes; it can only end, all of
-- it at once, through erase_asset. The runtime role has no DELETE of its own on
-- these tables, so naming a post in hci.erasing gets it nowhere.
CREATE OR REPLACE FUNCTION forbid_history_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_LEVEL = 'ROW' AND TG_OP = 'DELETE' THEN
    IF to_jsonb(OLD)->>'asset_id' = NULLIF(current_setting('hci.erasing', true), '') THEN
      RETURN OLD;
    END IF;
  END IF;
  RAISE EXCEPTION '% on % is forbidden: revision history is immutable', TG_OP, TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END $$;

-- Deletes a post and everything made from it. The answer says what stands in the way:
--   missing  there is no such post
--   live     a place still has it. "removed" names destinations that a person
--            says no longer do, for those that cannot be asked to take it down
--   busy     something is being sent about it
--   deleted  it is gone
CREATE FUNCTION erase_asset(ws CHAR(26), asset CHAR(26), removed CHAR(26)[]) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  posts CHAR(26)[]; -- on the blog: one for each time it was put up
  about CHAR(26)[]; -- what issues and links may name it by
BEGIN
  -- Whatever would add to the post waits for these locks, then finds nothing to add to.
  PERFORM 1 FROM content_assets a WHERE a.workspace_id = ws AND a.id = asset FOR UPDATE;
  IF NOT FOUND THEN
    RETURN 'missing';
  END IF;
  PERFORM 1 FROM publications p WHERE p.asset_id = asset FOR UPDATE;
  posts := ARRAY(SELECT DISTINCT o.post_id FROM publication_operations p JOIN owned_blog_applied_ops o ON o.ref = p.id WHERE p.asset_id = asset);
  about := posts || asset;

  IF EXISTS (SELECT 1 FROM publication_operations p WHERE p.asset_id = asset AND p.status IN ('queued','running','retry_wait','needs_reconciliation')) THEN
    RETURN 'busy';
  END IF;
  IF EXISTS (SELECT 1 FROM publications p WHERE p.asset_id = asset AND (p.remote_content_id IS NOT NULL OR p.status = 'unknown') AND p.destination_id <> ALL (removed))
     OR EXISTS (SELECT 1 FROM owned_blog_posts b WHERE b.workspace_id = ws AND b.id = ANY (posts) AND b.removed_at IS NULL) THEN
    RETURN 'live';
  END IF;
  -- Followers on other servers are told it is gone first; afterwards nobody would know whom to tell.
  IF EXISTS (SELECT 1 FROM site_keys k WHERE k.workspace_id = ws AND k.name = 'social' AND k.value::jsonb->>'on' = 'true')
     AND EXISTS (SELECT 1 FROM social_posts s WHERE s.workspace_id = ws AND s.post_id = ANY (posts) AND s.told AND NOT s.gone) THEN
    RETURN 'busy';
  END IF;

  PERFORM set_config('hci.erasing', asset, true);

  DELETE FROM newsletter_clicks c USING newsletter_links l WHERE l.workspace_id = ws AND l.post_id = ANY (about) AND c.workspace_id = ws AND c.code = l.code;
  DELETE FROM newsletter_links l WHERE l.workspace_id = ws AND l.post_id = ANY (about);
  DELETE FROM newsletter_feedback f WHERE f.workspace_id = ws AND f.post_id = ANY (about);
  DELETE FROM newsletter_deliveries d WHERE d.workspace_id = ws AND d.post_id = ANY (about);
  DELETE FROM newsletter_issues i WHERE i.workspace_id = ws AND i.post_id = ANY (about);

  -- What still waits to go to other servers, but not the news that it is gone.
  DELETE FROM social_deliveries d WHERE d.workspace_id = ws AND d.body::jsonb->>'type' IN ('Create','Update')
    AND EXISTS (SELECT 1 FROM unnest(posts) x WHERE position(x IN d.body) > 0);
  DELETE FROM social_notices n WHERE n.workspace_id = ws AND n.post_id = ANY (posts);
  DELETE FROM social_posts s WHERE s.workspace_id = ws AND s.post_id = ANY (posts);

  DELETE FROM comments c WHERE c.workspace_id = ws AND c.post_id = ANY (posts);
  DELETE FROM gift_links g WHERE g.workspace_id = ws AND g.post_id = ANY (posts);
  DELETE FROM owned_blog_members m WHERE m.workspace_id = ws AND m.post_id = ANY (posts);
  DELETE FROM owned_blog_applied_ops o WHERE o.workspace_id = ws AND o.post_id = ANY (posts);
  DELETE FROM owned_blog_posts b WHERE b.workspace_id = ws AND b.id = ANY (posts);

  DELETE FROM draft_links d WHERE d.workspace_id = ws AND d.asset_id = asset;
  DELETE FROM scheduled_posts s WHERE s.workspace_id = ws AND s.asset_id = asset;
  DELETE FROM editing e WHERE e.workspace_id = ws AND e.asset_id = asset;

  -- Answers kept for repeated requests may hold the text.
  DELETE FROM idempotency_records i WHERE i.workspace_id = ws AND i.resource_id IN (
    SELECT asset UNION ALL SELECT r.id FROM content_revisions r WHERE r.asset_id = asset
    UNION ALL SELECT c.id FROM content_conflicts c WHERE c.asset_id = asset
    UNION ALL SELECT s.id FROM content_sources s WHERE s.asset_id = asset
    UNION ALL SELECT o.id FROM source_observations o WHERE o.asset_id = asset
    UNION ALL SELECT p.id FROM publications p WHERE p.asset_id = asset
    UNION ALL SELECT p.id FROM publication_operations p WHERE p.asset_id = asset
    UNION ALL SELECT p.id FROM publication_requests p WHERE p.asset_id = asset);

  DELETE FROM publication_requests p WHERE p.asset_id = asset;
  DELETE FROM publication_operations p WHERE p.asset_id = asset;
  DELETE FROM publications p WHERE p.asset_id = asset;
  DELETE FROM content_conflicts c WHERE c.asset_id = asset;
  DELETE FROM source_observations o WHERE o.asset_id = asset;
  DELETE FROM content_sources s WHERE s.asset_id = asset;
  DELETE FROM content_revision_parents e WHERE e.asset_id = asset;
  UPDATE content_assets a SET head_revision_id = NULL WHERE a.id = asset;
  DELETE FROM content_revisions r WHERE r.asset_id = asset;
  DELETE FROM content_assets a WHERE a.id = asset;

  PERFORM set_config('hci.erasing', '', true);
  RETURN 'deleted';
END $$;
REVOKE ALL ON FUNCTION erase_asset(CHAR, CHAR, CHAR[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION erase_asset(CHAR, CHAR, CHAR[]) TO hci_runtime;
