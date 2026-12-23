-- Reader comments on the public blog. Nothing is shown until the owner approves
-- it, and nothing about the reader is kept beyond the name they chose to give.
CREATE TABLE comments (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  body TEXT NOT NULL CHECK (char_length(body) BETWEEN 2 AND 2000),
  reply TEXT NOT NULL DEFAULT '' CHECK (char_length(reply) <= 2000),
  approved BOOLEAN NOT NULL DEFAULT false,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts (workspace_id, id)
);
CREATE INDEX comments_post_idx ON comments (workspace_id, post_id, created_at);

-- Comments are closed until the owner opens them (site_keys 'comments' = 'on').
GRANT SELECT, UPDATE, DELETE ON comments TO hci_runtime;

-- The public process cannot read the table: an unapproved comment never reaches
-- it. It may only do these two things.
CREATE FUNCTION blog_comments(ws TEXT, post TEXT)
RETURNS TABLE (name TEXT, body TEXT, reply TEXT, created_at TIMESTAMPTZ)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT c.name, c.body, c.reply, c.created_at FROM comments c
  WHERE c.workspace_id = ws AND c.post_id = post AND c.approved
  ORDER BY c.created_at, c.id LIMIT 500
$$;

-- At most 100 an hour in all and 500 waiting, so a flood cannot bury the owner.
-- The same words sent twice are kept once.
CREATE FUNCTION blog_comment(ws TEXT, post TEXT, who TEXT, words TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM site_keys WHERE workspace_id = ws AND name = 'comments' AND value = 'on')
     OR NOT EXISTS (SELECT 1 FROM owned_blog_posts p WHERE p.workspace_id = ws AND p.id = post AND p.removed_at IS NULL)
     OR (SELECT count(*) FROM comments c WHERE c.workspace_id = ws AND c.created_at > now() - interval '1 hour') >= 100
     OR (SELECT count(*) FROM comments c WHERE c.workspace_id = ws AND NOT c.approved) >= 500 THEN
    RETURN false;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM comments c WHERE c.workspace_id = ws AND c.post_id = post AND c.body = words) THEN
    INSERT INTO comments (workspace_id, post_id, name, body) VALUES (ws, post, who, words);
  END IF;
  RETURN true;
END $$;

REVOKE ALL ON FUNCTION blog_comments(TEXT, TEXT), blog_comment(TEXT, TEXT, TEXT, TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION blog_comments(TEXT, TEXT), blog_comment(TEXT, TEXT, TEXT, TEXT) TO hci_blog;
