-- M4: the owned blog destination's own store (the "remote" for the owned-blog adapter).
CREATE TABLE owned_blog_posts (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  destination_id CHAR(26) NOT NULL,
  slug TEXT NOT NULL,
  title TEXT NOT NULL,
  html TEXT NOT NULL,
  document JSONB NOT NULL,
  version BIGINT NOT NULL CHECK (version > 0),
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  removed_at TIMESTAMPTZ,
  FOREIGN KEY (workspace_id, destination_id) REFERENCES destinations(workspace_id, id),
  UNIQUE (workspace_id, id)
);
CREATE UNIQUE INDEX owned_blog_posts_slug_uq ON owned_blog_posts(workspace_id, destination_id, slug) WHERE removed_at IS NULL;

-- One row per applied operation reference: makes Create/Update/Delete idempotent and lets
-- the worker ask "did operation X land?" after an ambiguous outcome.
CREATE TABLE owned_blog_applied_ops (
  ref CHAR(26) PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  post_id CHAR(26) NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('create','update','delete')),
  version BIGINT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL,
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts(workspace_id, id)
);

GRANT SELECT, INSERT, UPDATE ON owned_blog_posts TO hci_runtime;
GRANT SELECT, INSERT ON owned_blog_applied_ops TO hci_runtime;
