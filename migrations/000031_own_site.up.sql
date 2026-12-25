-- A site of one's own: themes the owner wrote, a bar for the team on the live
-- blog, a podcast address for each member, and readers who bring their friends.

-- A theme is a stylesheet over one of the blog's own layouts. Readers get css;
-- draft is what the owner is still working on.
CREATE TABLE own_themes (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  slug TEXT NOT NULL CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(slug) <= 40),
  css TEXT NOT NULL DEFAULT '' CHECK (octet_length(css) <= 204800),
  draft TEXT NOT NULL CHECK (octet_length(draft) <= 204800),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, slug)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON own_themes TO hci_runtime;
GRANT SELECT ON own_themes TO hci_blog;

-- Lets a browser show the team's bar on the blog. It opens nothing: the bar only
-- holds links to the editor, which asks who is there.
CREATE TABLE staff_passes (
  hash TEXT PRIMARY KEY, -- of the link's secret, then of the browser's
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
  editor TEXT NOT NULL, -- address of the editor
  entered BOOLEAN NOT NULL DEFAULT false,
  expires_at TIMESTAMPTZ NOT NULL DEFAULT now() + interval '10 minutes'
);
CREATE INDEX staff_passes_staff_idx ON staff_passes (staff_id);
GRANT SELECT, INSERT, DELETE ON staff_passes TO hci_runtime;

CREATE FUNCTION blog_staff_enter(ws TEXT, link TEXT, sess TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  UPDATE staff_passes SET hash = sess, entered = true, expires_at = now() + interval '30 days'
    WHERE hash = link AND workspace_id = ws AND NOT entered AND expires_at > now();
  RETURN FOUND;
END $$;

CREATE FUNCTION blog_staff(ws TEXT, sess TEXT) RETURNS TEXT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT p.editor FROM staff_passes p JOIN staff t ON t.id = p.staff_id AND t.removed_at IS NULL
  WHERE p.hash = sess AND p.workspace_id = ws AND p.entered AND p.expires_at > now()
$$;

CREATE FUNCTION blog_staff_leave(ws TEXT, sess TEXT) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  DELETE FROM staff_passes WHERE hash = sess AND workspace_id = ws
$$;

ALTER TABLE newsletter_subscribers
  ADD COLUMN podcast_hash TEXT UNIQUE, -- of the secret in their own podcast address
  ADD COLUMN invite_code TEXT UNIQUE,
  ADD COLUMN invited_by BIGINT REFERENCES newsletter_subscribers(id) ON DELETE SET NULL;
CREATE INDEX newsletter_subscribers_invited_idx ON newsletter_subscribers (invited_by) WHERE invited_by IS NOT NULL;

-- A new address stops the old one, for somebody whose address got around.
CREATE FUNCTION blog_podcast_key(ws TEXT, sess TEXT, key TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  UPDATE newsletter_subscribers SET podcast_hash = key WHERE id = reader_of(ws, sess, true);
  RETURN FOUND;
END $$;

-- The posts with sound that are not for everybody, as the holder of a podcast
-- address may read them. The first row, without a post, says the address is good.
CREATE FUNCTION blog_podcast(ws TEXT, key TEXT) RETURNS TABLE (post TEXT, html TEXT, keys TEXT[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  WITH who AS (SELECT id, reader_keys(id) AS k FROM newsletter_subscribers WHERE workspace_id = ws AND podcast_hash = key AND accounts_on(ws))
  SELECT '', '', k FROM who
  UNION ALL
  SELECT m.post_id, m.lead || m.rest, who.k FROM who, owned_blog_members m
    WHERE m.workspace_id = ws AND m.lead || m.rest LIKE '%<audio %' AND reader_may(ws, m.post_id, who.id)
$$;

-- Readers who bring friends. After invite_count of them a reader gets a label,
-- which can open posts to them.
ALTER TABLE newsletter_settings
  ADD COLUMN invites BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN invite_label BIGINT REFERENCES newsletter_labels(id) ON DELETE SET NULL,
  ADD COLUMN invite_count INT NOT NULL DEFAULT 3 CHECK (invite_count BETWEEN 1 AND 1000);

-- Friends count once they confirmed their address, and while they stay.
CREATE FUNCTION invited(who BIGINT) RETURNS INT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT count(*)::int FROM newsletter_subscribers WHERE invited_by = who AND status = 'active' AND confirmed_at IS NOT NULL
$$;

CREATE FUNCTION blog_invite(ws TEXT, sess TEXT) RETURNS TABLE (code TEXT, friends INT, needed INT, reward TEXT)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE sub BIGINT := reader_of(ws, sess, false);
BEGIN
  IF sub IS NULL OR NOT EXISTS (SELECT 1 FROM newsletter_settings t WHERE t.workspace_id = ws AND t.invites) THEN RETURN; END IF;
  UPDATE newsletter_subscribers SET invite_code = substr(replace(gen_random_uuid()::text, '-', ''), 1, 12) WHERE id = sub AND invite_code IS NULL;
  RETURN QUERY SELECT n.invite_code, invited(sub), t.invite_count, COALESCE(l.name, '')
    FROM newsletter_subscribers n, newsletter_settings t LEFT JOIN newsletter_labels l ON l.id = t.invite_label WHERE n.id = sub AND t.workspace_id = ws;
END $$;

-- As blog_sign_up, for somebody a friend sent. Who was subscribed before is nobody's find.
CREATE FUNCTION blog_sign_up(ws TEXT, addr TEXT, tok TEXT, who TEXT, wanted BIGINT[], tag TEXT, friend TEXT) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  PERFORM blog_sign_up(ws, addr, tok, who, wanted, tag);
  UPDATE newsletter_subscribers s SET invited_by = f.id FROM newsletter_subscribers f, newsletter_settings t
    WHERE s.workspace_id = ws AND s.email = addr AND s.status = 'pending' AND s.confirmed_at IS NULL AND s.account_at IS NULL AND s.invited_by IS NULL
      AND f.workspace_id = ws AND f.invite_code = friend AND f.id <> s.id AND t.workspace_id = ws AND t.invites;
END $$;

CREATE FUNCTION invite_reward() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  INSERT INTO newsletter_labelled (label_id, subscriber_id)
    SELECT t.invite_label, NEW.invited_by FROM newsletter_settings t
    WHERE t.workspace_id = NEW.workspace_id AND t.invites AND t.invite_label IS NOT NULL AND invited(NEW.invited_by) >= t.invite_count
    ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;
CREATE TRIGGER invite_reward AFTER UPDATE OF status ON newsletter_subscribers
  FOR EACH ROW WHEN (NEW.status = 'active' AND OLD.status <> 'active' AND NEW.invited_by IS NOT NULL) EXECUTE FUNCTION invite_reward();

REVOKE ALL ON FUNCTION blog_staff_enter(TEXT, TEXT, TEXT), blog_staff(TEXT, TEXT), blog_staff_leave(TEXT, TEXT), blog_podcast_key(TEXT, TEXT, TEXT),
  blog_podcast(TEXT, TEXT), invited(BIGINT), blog_invite(TEXT, TEXT), blog_sign_up(TEXT, TEXT, TEXT, TEXT, BIGINT[], TEXT, TEXT), invite_reward() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION blog_staff_enter(TEXT, TEXT, TEXT), blog_staff(TEXT, TEXT), blog_staff_leave(TEXT, TEXT), blog_podcast_key(TEXT, TEXT, TEXT),
  blog_podcast(TEXT, TEXT), blog_invite(TEXT, TEXT), blog_sign_up(TEXT, TEXT, TEXT, TEXT, BIGINT[], TEXT, TEXT) TO hci_blog;
GRANT EXECUTE ON FUNCTION invited(BIGINT) TO hci_runtime;
