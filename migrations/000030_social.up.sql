-- The social web (ActivityPub): people on Mastodon and other servers follow the
-- blog, and the blog follows them. What everybody may know about the account is in
-- site_keys 'social'; its private key is in secrets, as SOCIAL_KEY.

-- Accounts elsewhere that follow the blog, are followed by it, or wrote something kept here.
CREATE TABLE social_people (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  uri TEXT NOT NULL,
  handle TEXT NOT NULL, -- name@server
  name TEXT NOT NULL,
  url TEXT NOT NULL,
  picture TEXT NOT NULL DEFAULT '',
  inbox TEXT NOT NULL,
  shared_inbox TEXT NOT NULL DEFAULT '',
  key_id TEXT NOT NULL,
  public_key TEXT NOT NULL,
  fetched_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  follower_since TIMESTAMPTZ,
  followed TEXT NOT NULL DEFAULT '' CHECK (followed IN ('','asked','yes')), -- by the blog
  follow_uri TEXT NOT NULL DEFAULT '',
  blocked BOOLEAN NOT NULL DEFAULT false,
  UNIQUE (workspace_id, uri)
);
CREATE TABLE social_blocked_servers (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  host TEXT NOT NULL CHECK (host = lower(host) AND char_length(host) BETWEEN 1 AND 253),
  PRIMARY KEY (workspace_id, host)
);

-- What people the blog follows wrote, what was written to the blog, and the blog's own notes.
CREATE TABLE social_items (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  uri TEXT NOT NULL,
  person_id BIGINT REFERENCES social_people(id) ON DELETE CASCADE, -- null: the blog itself
  url TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  warning TEXT NOT NULL DEFAULT '',
  html TEXT NOT NULL, -- cleaned before it is stored
  pictures JSONB NOT NULL DEFAULT '[]',
  answers TEXT NOT NULL DEFAULT '', -- the address of what it replies to
  private BOOLEAN NOT NULL DEFAULT false,
  followed BOOLEAN NOT NULL DEFAULT false, -- belongs in the reader
  boosted_by BIGINT REFERENCES social_people(id) ON DELETE SET NULL,
  like_uri TEXT NOT NULL DEFAULT '', -- the blog liked or passed it on
  boost_uri TEXT NOT NULL DEFAULT '',
  object JSONB, -- own notes: as other servers get them
  at TIMESTAMPTZ NOT NULL,
  UNIQUE (workspace_id, uri)
);
CREATE INDEX social_items_newest_idx ON social_items (workspace_id, at DESC);

CREATE TABLE social_notices (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  kind TEXT NOT NULL CHECK (kind IN ('follow','like','boost','reply','mention')),
  person_id BIGINT NOT NULL REFERENCES social_people(id) ON DELETE CASCADE,
  item_id BIGINT REFERENCES social_items(id) ON DELETE CASCADE,
  post_id CHAR(26),
  at TIMESTAMPTZ NOT NULL DEFAULT now(),
  seen BOOLEAN NOT NULL DEFAULT false,
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts (workspace_id, id)
);
CREATE UNIQUE INDEX social_notices_once_idx ON social_notices (workspace_id, kind, person_id, COALESCE(item_id, 0), COALESCE(post_id, ''));
CREATE INDEX social_notices_post_idx ON social_notices (workspace_id, post_id) WHERE post_id IS NOT NULL;

-- Which version of each post followers were told about.
CREATE TABLE social_posts (
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  version BIGINT NOT NULL,
  told BOOLEAN NOT NULL, -- false: it was there before the account, so nobody was told
  gone BOOLEAN NOT NULL DEFAULT false,
  PRIMARY KEY (workspace_id, post_id),
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts (workspace_id, id)
);

-- Messages as they came in. The public process only stores them; the worker checks
-- who signed them, because that needs a request to another server.
CREATE TABLE social_inbox (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  headers JSONB NOT NULL,
  body BYTEA NOT NULL CHECK (octet_length(body) <= 262144),
  at TIMESTAMPTZ NOT NULL DEFAULT now(),
  due TIMESTAMPTZ NOT NULL DEFAULT now(),
  tries INT NOT NULL DEFAULT 0
);
CREATE TABLE social_deliveries (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  inbox TEXT NOT NULL,
  body TEXT NOT NULL,
  due TIMESTAMPTZ NOT NULL DEFAULT now(),
  tries INT NOT NULL DEFAULT 0
);
CREATE INDEX social_inbox_due_idx ON social_inbox (workspace_id, due);
CREATE INDEX social_deliveries_due_idx ON social_deliveries (workspace_id, due);

GRANT SELECT, INSERT, UPDATE, DELETE ON social_people, social_blocked_servers, social_items, social_notices, social_posts, social_inbox, social_deliveries TO hci_runtime;

-- The public process reads none of these tables. It may do these four things.

-- Keeps a message for the worker. False: too many wait already. Servers tell everybody
-- they know when an account closes; that says nothing here unless the account is known.
CREATE FUNCTION blog_social_receive(ws TEXT, kind TEXT, actor TEXT, heads JSONB, message BYTEA) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF kind = 'Delete' AND NOT EXISTS (SELECT 1 FROM social_people p WHERE p.workspace_id = ws AND p.uri = actor) THEN RETURN 'ignored'; END IF;
  IF (SELECT count(*) FROM (SELECT 1 FROM social_inbox i WHERE i.workspace_id = ws LIMIT 2000) x) >= 2000 THEN RETURN 'full'; END IF;
  INSERT INTO social_inbox (workspace_id, headers, body) VALUES (ws, heads, message);
  RETURN 'kept';
END $$;

CREATE FUNCTION blog_social_counts(ws TEXT) RETURNS TABLE (followers BIGINT, following BIGINT, notes BIGINT)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT (SELECT count(*) FROM social_people WHERE workspace_id = ws AND follower_since IS NOT NULL),
    (SELECT count(*) FROM social_people WHERE workspace_id = ws AND followed = 'yes'),
    (SELECT count(*) FROM social_items WHERE workspace_id = ws AND person_id IS NULL AND NOT private)
$$;

CREATE FUNCTION blog_social_post(ws TEXT, post TEXT) RETURNS TABLE (likes BIGINT, boosts BIGINT)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT count(*) FILTER (WHERE kind = 'like'), count(*) FILTER (WHERE kind = 'boost')
  FROM social_notices WHERE workspace_id = ws AND post_id = post
$$;

-- The blog's own public notes, newest first; one of them if note is given.
CREATE FUNCTION blog_social_notes(ws TEXT, note TEXT) RETURNS TABLE (object TEXT, html TEXT, at TIMESTAMPTZ)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT i.object::text, i.html, i.at FROM social_items i
  WHERE i.workspace_id = ws AND i.person_id IS NULL AND NOT i.private AND (note = '' OR i.uri = note)
  ORDER BY i.at DESC LIMIT 20
$$;

REVOKE ALL ON FUNCTION blog_social_receive(TEXT, TEXT, TEXT, JSONB, BYTEA), blog_social_counts(TEXT), blog_social_post(TEXT, TEXT), blog_social_notes(TEXT, TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION blog_social_receive(TEXT, TEXT, TEXT, JSONB, BYTEA), blog_social_counts(TEXT), blog_social_post(TEXT, TEXT), blog_social_notes(TEXT, TEXT) TO hci_blog;
