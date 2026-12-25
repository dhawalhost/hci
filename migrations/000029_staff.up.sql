-- The people who write and run the blog. Who owns it is not decided here: that is
-- HCI_ADMIN_ALLOWED_EMAILS, so nobody can lock the owner out from inside.
-- A row is never deleted: posts and the activity log keep naming the person.
CREATE TABLE staff (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  email TEXT NOT NULL CHECK (email = lower(email) AND char_length(email) BETWEEN 3 AND 254),
  subject TEXT NOT NULL DEFAULT '', -- who the sign-in provider says it is
  role TEXT NOT NULL CHECK (role IN ('owner','administrator','editor','author','contributor')),
  name TEXT NOT NULL DEFAULT '' CHECK (char_length(name) <= 60),
  -- The address of the author page. Posts name their authors by it, so it never
  -- changes and is never given to somebody else.
  slug TEXT CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(slug) <= 80),
  bio TEXT NOT NULL DEFAULT '' CHECK (char_length(bio) <= 500),
  picture TEXT NOT NULL DEFAULT '' CHECK (char_length(picture) <= 1000),
  website TEXT NOT NULL DEFAULT '' CHECK (char_length(website) <= 500),
  -- Emails this person asked for. Null: none. Otherwise, told of everything until then.
  comments_told TIMESTAMPTZ,
  sign_ups_told TIMESTAMPTZ,
  requests_told TIMESTAMPTZ,
  answers_told TIMESTAMPTZ,
  alerted_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  joined_at TIMESTAMPTZ, -- first signed in
  seen_at TIMESTAMPTZ,
  removed_at TIMESTAMPTZ,
  CHECK (slug IS NOT NULL OR name = ''),
  UNIQUE (workspace_id, email),
  UNIQUE (workspace_id, slug)
);
GRANT SELECT, INSERT, UPDATE ON staff TO hci_runtime;
-- What an author page shows. The public process cannot read an email address or a role.
GRANT SELECT (workspace_id, slug, name, bio, picture, website) ON staff TO hci_blog;

-- Who has a post open. A row counts for a minute.
CREATE TABLE editing (
  workspace_id CHAR(26) NOT NULL,
  asset_id CHAR(26) NOT NULL,
  staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
  seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, asset_id, staff_id),
  FOREIGN KEY (workspace_id, asset_id) REFERENCES content_assets (workspace_id, id)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON editing TO hci_runtime;

-- The activity log reads the newest events of a workspace.
CREATE INDEX audit_newest_idx ON audit_events (workspace_id, id DESC);
