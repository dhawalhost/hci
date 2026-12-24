-- How many people read what, without following anybody.
--
-- A visitor is a keyed hash of address and browser. The key is random, lasts one
-- day and is then destroyed, so nobody can be recognised the next day, and the
-- hash cannot be turned back into an address. No cookie, address or browser name
-- is stored.
CREATE TABLE visit_days (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  day DATE NOT NULL,
  salt BYTEA,                        -- NULL once the day is over
  pages INT NOT NULL DEFAULT 0,      -- rows written, to stop a flood
  PRIMARY KEY (workspace_id, day)
);

CREATE TABLE visits (
  workspace_id CHAR(26) NOT NULL,
  day DATE NOT NULL,
  visitor BYTEA NOT NULL CHECK (octet_length(visitor) = 16),
  path TEXT NOT NULL CHECK (char_length(path) <= 300),
  source TEXT NOT NULL DEFAULT '' CHECK (char_length(source) <= 100), -- empty: not known
  country TEXT NOT NULL DEFAULT '' CHECK (country ~ '^([A-Z]{2})?$'),
  device TEXT NOT NULL CHECK (device IN ('computer','phone','tablet')),
  views INT NOT NULL DEFAULT 1,
  first_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, day, visitor, path),
  FOREIGN KEY (workspace_id, day) REFERENCES visit_days (workspace_id, day)
);
CREATE INDEX visits_path_idx ON visits (workspace_id, path, day);

-- Links in emails go through the blog, so clicks can be counted.
CREATE TABLE newsletter_links (
  workspace_id CHAR(26) NOT NULL,
  code TEXT NOT NULL,
  post_id CHAR(26) NOT NULL,
  url TEXT NOT NULL CHECK (url ~ '^https?://' AND char_length(url) <= 2000),
  PRIMARY KEY (workspace_id, code),
  FOREIGN KEY (workspace_id, post_id) REFERENCES newsletter_issues (workspace_id, post_id)
);
CREATE TABLE newsletter_clicks (
  workspace_id CHAR(26) NOT NULL,
  code TEXT NOT NULL,
  day DATE NOT NULL,
  visitor BYTEA NOT NULL CHECK (octet_length(visitor) = 16),
  PRIMARY KEY (workspace_id, code, day, visitor),
  FOREIGN KEY (workspace_id, code) REFERENCES newsletter_links (workspace_id, code)
);

-- Which page and which site brought a sign-up, and when somebody left.
ALTER TABLE newsletter_subscribers
  ADD COLUMN joined_path TEXT NOT NULL DEFAULT '',
  ADD COLUMN joined_source TEXT NOT NULL DEFAULT '',
  ADD COLUMN left_at TIMESTAMPTZ;

GRANT SELECT ON visit_days, visits, newsletter_clicks TO hci_runtime;
GRANT SELECT, INSERT ON newsletter_links TO hci_runtime;

-- The public process cannot read any of this. It may ask for today's key, and
-- add to the figures. Counting stops when site_keys 'visits' is 'off'.
CREATE FUNCTION blog_visit_key(ws TEXT) RETURNS BYTEA
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  today DATE := (now() AT TIME ZONE 'UTC')::date;
  k BYTEA;
BEGIN
  IF EXISTS (SELECT 1 FROM site_keys WHERE workspace_id = ws AND name = 'visits' AND value = 'off') THEN
    RETURN NULL;
  END IF;
  -- Two random ids are 244 random bits, and need no extension.
  INSERT INTO visit_days (workspace_id, day, salt)
  VALUES (ws, today, uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid())) ON CONFLICT DO NOTHING;
  IF FOUND THEN -- a new day: forget the old key, and what is over two years old
    UPDATE visit_days SET salt = NULL WHERE workspace_id = ws AND day < today AND salt IS NOT NULL;
    DELETE FROM visits WHERE workspace_id = ws AND day < today - 730;
    DELETE FROM newsletter_clicks WHERE workspace_id = ws AND day < today - 730;
    DELETE FROM visit_days WHERE workspace_id = ws AND day < today - 730;
  END IF;
  SELECT salt INTO k FROM visit_days WHERE workspace_id = ws AND day = today;
  RETURN k;
END $$;

-- At most 50,000 rows a day, so a flood cannot fill the database.
CREATE FUNCTION blog_visit(ws TEXT, who BYTEA, at TEXT, came TEXT, land TEXT, dev TEXT) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE today DATE := (now() AT TIME ZONE 'UTC')::date;
BEGIN
  UPDATE visits SET views = views + 1, last_at = now(), source = CASE WHEN source = '' THEN came ELSE source END
  WHERE workspace_id = ws AND day = today AND visitor = who AND path = at;
  IF FOUND THEN RETURN; END IF;
  UPDATE visit_days SET pages = pages + 1 WHERE workspace_id = ws AND day = today AND pages < 50000;
  IF NOT FOUND THEN RETURN; END IF;
  INSERT INTO visits (workspace_id, day, visitor, path, source, country, device) VALUES (ws, today, who, at, came, land, dev)
  ON CONFLICT (workspace_id, day, visitor, path) DO UPDATE SET views = visits.views + 1, last_at = now();
END $$;

-- Where an email link leads. who is NULL when the click should not be counted.
CREATE FUNCTION blog_click(ws TEXT, link TEXT, who BYTEA) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  today DATE := (now() AT TIME ZONE 'UTC')::date;
  goes TEXT;
BEGIN
  SELECT url INTO goes FROM newsletter_links WHERE workspace_id = ws AND code = link;
  IF goes IS NOT NULL AND who IS NOT NULL AND NOT EXISTS (SELECT 1 FROM newsletter_clicks WHERE workspace_id = ws AND code = link AND day = today AND visitor = who) THEN
    UPDATE visit_days SET pages = pages + 1 WHERE workspace_id = ws AND day = today AND pages < 50000;
    IF FOUND THEN
      INSERT INTO newsletter_clicks (workspace_id, code, day, visitor) VALUES (ws, link, today, who) ON CONFLICT DO NOTHING;
    END IF;
  END IF;
  RETURN goes;
END $$;

-- Notes what brought a new sign-up: the page it was made on, and the site the
-- reader came from today. The first answer stays.
CREATE FUNCTION blog_joined(ws TEXT, addr TEXT, at TEXT, who BYTEA) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE today DATE := (now() AT TIME ZONE 'UTC')::date;
BEGIN
  UPDATE newsletter_subscribers SET
    -- From the sign-up page itself, credit the post they read last.
    joined_path = CASE WHEN at <> '/subscribe' THEN at ELSE COALESCE((SELECT v.path FROM visits v
      WHERE v.workspace_id = ws AND v.day = today AND v.visitor = who AND v.path LIKE '/posts/%' ORDER BY v.last_at DESC LIMIT 1), at) END,
    joined_source = COALESCE((SELECT v.source FROM visits v
      WHERE v.workspace_id = ws AND v.day = today AND v.visitor = who AND v.source <> '' ORDER BY v.first_at LIMIT 1), '')
  WHERE workspace_id = ws AND email = addr AND joined_path = '' AND status = 'pending' AND created_at > now() - interval '1 minute';
END $$;

CREATE OR REPLACE FUNCTION blog_confirm(ws TEXT, tok TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  UPDATE newsletter_subscribers SET status = 'active', confirm_due = false, left_at = NULL,
    confirmed_at = CASE WHEN confirmed_at IS NULL OR left_at IS NOT NULL THEN now() ELSE confirmed_at END
  WHERE workspace_id = ws AND token = tok AND status IN ('pending','active');
  RETURN FOUND;
END $$;

CREATE OR REPLACE FUNCTION blog_unsubscribe(ws TEXT, tok TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE who BIGINT;
BEGIN
  UPDATE newsletter_subscribers SET status = 'unsubscribed', confirm_due = false, left_at = COALESCE(left_at, now())
  WHERE workspace_id = ws AND token = tok RETURNING id INTO who;
  IF who IS NULL THEN
    RETURN false;
  END IF;
  UPDATE newsletter_deliveries SET state = 'failed' WHERE subscriber_id = who AND state = 'queued';
  RETURN true;
END $$;

REVOKE ALL ON FUNCTION blog_visit_key(TEXT), blog_visit(TEXT, BYTEA, TEXT, TEXT, TEXT, TEXT), blog_click(TEXT, TEXT, BYTEA), blog_joined(TEXT, TEXT, TEXT, BYTEA) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION blog_visit_key(TEXT), blog_visit(TEXT, BYTEA, TEXT, TEXT, TEXT, TEXT), blog_click(TEXT, TEXT, BYTEA), blog_joined(TEXT, TEXT, TEXT, BYTEA) TO hci_blog;
