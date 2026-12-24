-- A post set to go out later. It names one saved version: an assistant's edit
-- made in the meantime must not go public with it.
CREATE TABLE scheduled_posts (
  workspace_id CHAR(26) NOT NULL,
  asset_id CHAR(26) NOT NULL,
  revision_id CHAR(26) NOT NULL,
  destinations TEXT[] NOT NULL CHECK (cardinality(destinations) > 0),
  draft BOOLEAN NOT NULL DEFAULT false,  -- keep the copies that can be drafts as drafts
  email BOOLEAN NOT NULL DEFAULT false,  -- also send it to subscribers
  publish_at TIMESTAMPTZ NOT NULL,
  actor_id TEXT NOT NULL,
  attempts INT NOT NULL DEFAULT 0,
  claimed_until TIMESTAMPTZ,             -- a worker is on it until then
  problem TEXT NOT NULL DEFAULT '',      -- why it did not go out; empty: still waiting
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, asset_id),
  FOREIGN KEY (workspace_id, asset_id) REFERENCES content_assets (workspace_id, id)
);
CREATE INDEX scheduled_posts_due_idx ON scheduled_posts (publish_at) WHERE problem = '';
GRANT SELECT, INSERT, UPDATE, DELETE ON scheduled_posts TO hci_runtime;

-- A private link to read a draft. Only a hash of the link's secret is kept.
CREATE TABLE draft_links (
  workspace_id CHAR(26) NOT NULL,
  asset_id CHAR(26) NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  cover TEXT NOT NULL DEFAULT '',
  html TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (workspace_id, asset_id),
  FOREIGN KEY (workspace_id, asset_id) REFERENCES content_assets (workspace_id, id)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON draft_links TO hci_runtime;

-- The public process cannot list drafts. It can only open one it is given the link to.
CREATE FUNCTION blog_draft(ws TEXT, hash TEXT)
RETURNS TABLE (title TEXT, description TEXT, cover TEXT, html TEXT, updated_at TIMESTAMPTZ)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT d.title, d.description, d.cover, d.html, d.updated_at FROM draft_links d
  WHERE d.workspace_id = ws AND d.token_hash = hash AND d.expires_at > now()
$$;
REVOKE ALL ON FUNCTION blog_draft(TEXT, TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION blog_draft(TEXT, TEXT) TO hci_blog;

-- Pieces of text the writer keeps to use again.
CREATE TABLE snippets (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  body TEXT NOT NULL CHECK (char_length(body) BETWEEN 1 AND 20000),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, name)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON snippets TO hci_runtime;

-- WebP pictures.
ALTER TABLE media DROP CONSTRAINT media_name_check, DROP CONSTRAINT media_content_type_check;
ALTER TABLE media ADD CONSTRAINT media_name_check CHECK (name ~ '^[0-9a-f]{64}\.(jpg|png|gif|webp)$'),
  ADD CONSTRAINT media_content_type_check CHECK (content_type IN ('image/jpeg','image/png','image/gif','image/webp'));
