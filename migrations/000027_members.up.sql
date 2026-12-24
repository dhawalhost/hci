-- Reader accounts, posts for some readers only, and comments that readers can
-- answer, like, report and take back.

-- ---- accounts ----------------------------------------------------------------
-- An account is a subscriber who has signed in. It does not mean they get email:
-- status says that, as before.
ALTER TABLE newsletter_subscribers
  ADD COLUMN account_at TIMESTAMPTZ,                     -- first signed in
  ADD COLUMN seen_at TIMESTAMPTZ,                        -- last here, to the day
  ADD COLUMN tell_replies BOOLEAN NOT NULL DEFAULT true; -- email them when somebody answers

-- One request to sign in. The worker makes the link and the code when it sends
-- them, so only their hashes are ever stored.
CREATE TABLE reader_sign_ins (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  email TEXT NOT NULL,
  ask_hash TEXT UNIQUE,       -- of a secret in the page that asked: the code works only there
  link_hash TEXT UNIQUE,
  code_hash TEXT,
  back TEXT NOT NULL DEFAULT '' CHECK (char_length(back) <= 300), -- page to return to
  viewer BOOLEAN NOT NULL DEFAULT false, -- the owner, looking at the blog as this reader
  tries INT NOT NULL DEFAULT 0,          -- wrong codes
  attempts INT NOT NULL DEFAULT 0,       -- to send it
  next_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  sent_at TIMESTAMPTZ,
  used_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX reader_sign_ins_email_idx ON reader_sign_ins (workspace_id, email, created_at);

CREATE TABLE reader_sessions (
  hash TEXT PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  viewer BOOLEAN NOT NULL DEFAULT false, -- may look, but do nothing in the reader's name
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX reader_sessions_who_idx ON reader_sessions (subscriber_id);

-- What else the owner wants to know about readers.
CREATE TABLE reader_fields (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  kind TEXT NOT NULL DEFAULT 'text' CHECK (kind IN ('text','yes')),
  asked BOOLEAN NOT NULL DEFAULT true, -- on the reader's account page; otherwise only the owner sees it
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX reader_fields_name_uq ON reader_fields (workspace_id, lower(name));
CREATE TABLE reader_answers (
  field_id BIGINT NOT NULL REFERENCES reader_fields(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  value TEXT NOT NULL CHECK (char_length(value) BETWEEN 1 AND 300),
  PRIMARY KEY (field_id, subscriber_id)
);
CREATE INDEX reader_answers_who_idx ON reader_answers (subscriber_id);

-- Posts name labels, so a renamed label must go on opening them.
ALTER TABLE newsletter_labels ADD COLUMN was TEXT[] NOT NULL DEFAULT '{}';
CREATE FUNCTION newsletter_label_renamed() RETURNS trigger LANGUAGE plpgsql SET search_path = public AS $$
BEGIN
  IF lower(NEW.name) <> lower(OLD.name) THEN
    NEW.was := array_append(array_remove(OLD.was, lower(NEW.name)), lower(OLD.name));
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER newsletter_label_renamed BEFORE UPDATE OF name ON newsletter_labels
  FOR EACH ROW EXECUTE FUNCTION newsletter_label_renamed();

-- What a reader can open: 'members' and one 'label:name' for each label. A
-- former name counts only until another label takes it.
CREATE FUNCTION reader_keys(who BIGINT) RETURNS TEXT[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT CASE WHEN who IS NULL THEN '{}' ELSE ARRAY['members'] || ARRAY(
    SELECT 'label:' || lower(b.name) FROM newsletter_labelled x JOIN newsletter_labels b ON b.id = x.label_id WHERE x.subscriber_id = who
    UNION
    SELECT 'label:' || w FROM newsletter_labelled x JOIN newsletter_labels b ON b.id = x.label_id, unnest(b.was) w
    WHERE x.subscriber_id = who AND NOT EXISTS (SELECT 1 FROM newsletter_labels o WHERE o.workspace_id = b.workspace_id AND lower(o.name) = w)) END
$$;

-- ---- posts for some readers ----------------------------------------------------
-- owned_blog_posts keeps only what everybody may read. The rest of a post lives
-- here, where the public process cannot look: it gets a reader's part from
-- blog_read, which checks who is asking.
CREATE TABLE owned_blog_members (
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  access TEXT[] NOT NULL DEFAULT '{}', -- any of these keys opens the rest; none: it is open
  lead TEXT NOT NULL,                  -- up to where the public part ends, with the parts for some readers marked
  rest TEXT NOT NULL DEFAULT '',
  document JSONB NOT NULL,             -- all of it
  sha256 TEXT NOT NULL,
  PRIMARY KEY (workspace_id, post_id),
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts (workspace_id, id)
);

-- What an emailed post needs to know about its readers.
ALTER TABLE newsletter_issues ADD COLUMN access TEXT[] NOT NULL DEFAULT '{}';

-- A link that opens one such post for whoever has it.
CREATE TABLE gift_links (
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  opens INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, post_id),
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts (workspace_id, id)
);

-- ---- comments --------------------------------------------------------------------
ALTER TABLE comments
  DROP CONSTRAINT comments_body_check,
  ADD COLUMN subscriber_id BIGINT REFERENCES newsletter_subscribers(id) ON DELETE SET NULL,
  ADD COLUMN parent_id BIGINT REFERENCES comments(id) ON DELETE CASCADE,   -- one level deep
  ADD COLUMN answers_id BIGINT REFERENCES comments(id) ON DELETE SET NULL, -- the one it answers: the parent, or another under it
  ADD COLUMN pinned BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN gone BOOLEAN NOT NULL DEFAULT false, -- taken back, but others had answered it
  ADD COLUMN edited_at TIMESTAMPTZ,
  ADD COLUMN tell_due BOOLEAN NOT NULL DEFAULT false,       -- email the one it answers
  ADD COLUMN reply_tell_due BOOLEAN NOT NULL DEFAULT false, -- email its writer about the author's reply
  ADD CONSTRAINT comments_body_check CHECK (gone OR char_length(body) BETWEEN 2 AND 2000);
CREATE INDEX comments_parent_idx ON comments (parent_id);
CREATE INDEX comments_answers_idx ON comments (answers_id);
CREATE INDEX comments_who_idx ON comments (subscriber_id);
CREATE INDEX comments_tell_idx ON comments (id) WHERE tell_due OR reply_tell_due;

CREATE TABLE comment_likes (
  comment_id BIGINT NOT NULL REFERENCES comments(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  PRIMARY KEY (comment_id, subscriber_id)
);
CREATE TABLE comment_reports (
  comment_id BIGINT NOT NULL REFERENCES comments(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (comment_id, subscriber_id)
);

-- Whether the visitor was signed in. Not who it was.
ALTER TABLE visits ADD COLUMN member BOOLEAN NOT NULL DEFAULT false;

GRANT SELECT, INSERT, UPDATE, DELETE ON reader_sign_ins, reader_fields, reader_answers, owned_blog_members, gift_links TO hci_runtime;
GRANT SELECT, DELETE ON reader_sessions, comment_likes, comment_reports TO hci_runtime;

-- ---- what the public process may do ------------------------------------------------
-- Everything below takes hashes of the secrets, never the secrets.

CREATE FUNCTION accounts_on(ws TEXT) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT EXISTS (SELECT 1 FROM site_keys WHERE workspace_id = ws AND name = 'accounts' AND value = 'on')
$$;

-- The reader a session belongs to. acts: they want to do something, which the
-- owner looking around as them may not.
CREATE FUNCTION reader_of(ws TEXT, sess TEXT, acts BOOLEAN) RETURNS BIGINT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT subscriber_id FROM reader_sessions
  WHERE hash = sess AND workspace_id = ws AND expires_at > now() AND NOT (acts AND viewer) AND accounts_on(ws)
$$;

-- Asks for a sign-in email. The answer does not say whether the address is known
-- or was refused. At most 5 an hour for an address and 300 in all.
CREATE FUNCTION blog_sign_in_ask(ws TEXT, addr TEXT, ask TEXT, at TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF NOT accounts_on(ws) OR (SELECT count(*) FROM reader_sign_ins WHERE workspace_id = ws AND created_at > now() - interval '1 hour') >= 300 THEN
    RETURN false;
  END IF;
  DELETE FROM reader_sign_ins WHERE workspace_id = ws AND created_at < now() - interval '1 day';
  IF (SELECT count(*) FROM reader_sign_ins WHERE workspace_id = ws AND email = addr AND NOT viewer AND created_at > now() - interval '1 hour') >= 5
     OR EXISTS (SELECT 1 FROM newsletter_settings k, regexp_split_to_table(k.blocked_domains, '\s+') d
       WHERE k.workspace_id = ws AND d <> '' AND right('.' || split_part(addr, '@', 2), char_length(d) + 1) = '.' || d) THEN
    RETURN true;
  END IF;
  INSERT INTO reader_sign_ins (workspace_id, email, ask_hash, back) VALUES (ws, addr, ask, left(at, 300));
  RETURN true;
END $$;

-- Opens a session for a request that was proven. Returns 'new' the first time.
CREATE FUNCTION reader_enter(req BIGINT, sess TEXT) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  r reader_sign_ins;
  sub BIGINT;
  fresh BOOLEAN;
BEGIN
  UPDATE reader_sign_ins SET used_at = now() WHERE id = req RETURNING * INTO r;
  INSERT INTO newsletter_subscribers (workspace_id, email, status, token, confirm_due)
    VALUES (r.workspace_id, r.email, 'unsubscribed', replace(gen_random_uuid()::text || gen_random_uuid()::text, '-', ''), false)
    ON CONFLICT (workspace_id, email) DO NOTHING RETURNING id INTO sub;
  IF sub IS NOT NULL THEN -- an account is not a subscription: they choose that themselves
    DELETE FROM newsletter_members WHERE subscriber_id = sub;
  ELSE
    SELECT id INTO sub FROM newsletter_subscribers WHERE workspace_id = r.workspace_id AND email = r.email;
  END IF;
  DELETE FROM reader_sessions WHERE expires_at < now();
  IF r.viewer THEN
    INSERT INTO reader_sessions (hash, workspace_id, subscriber_id, viewer, expires_at) VALUES (sess, r.workspace_id, sub, true, now() + interval '1 hour');
    RETURN 'ok';
  END IF;
  SELECT account_at IS NULL INTO fresh FROM newsletter_subscribers WHERE id = sub FOR UPDATE;
  UPDATE newsletter_subscribers SET account_at = COALESCE(account_at, now()), seen_at = now() WHERE id = sub;
  INSERT INTO reader_sessions (hash, workspace_id, subscriber_id, expires_at) VALUES (sess, r.workspace_id, sub, now() + interval '90 days');
  DELETE FROM reader_sessions WHERE hash IN (SELECT hash FROM reader_sessions WHERE subscriber_id = sub AND NOT viewer ORDER BY created_at DESC OFFSET 20);
  RETURN CASE WHEN fresh THEN 'new' ELSE 'ok' END;
END $$;

-- The code works only in the page that asked for it, for 20 minutes, with 5 tries.
CREATE FUNCTION blog_sign_in_code(ws TEXT, ask TEXT, code TEXT, sess TEXT) RETURNS TABLE (said TEXT, goes TEXT)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE r reader_sign_ins;
BEGIN
  SELECT * INTO r FROM reader_sign_ins WHERE workspace_id = ws AND ask_hash = ask AND used_at IS NULL AND NOT viewer
    AND created_at > now() - interval '30 minutes' FOR UPDATE;
  IF r.id IS NULL OR r.tries >= 5 OR NOT accounts_on(ws) OR r.sent_at < now() - interval '20 minutes' THEN
    RETURN QUERY SELECT 'gone'::TEXT, ''::TEXT;
  ELSIF r.code_hash IS DISTINCT FROM encode(sha256(convert_to(ask || ':' || code, 'UTF8')), 'hex') THEN
    UPDATE reader_sign_ins SET tries = tries + 1 WHERE id = r.id;
    RETURN QUERY SELECT 'wrong'::TEXT, ''::TEXT;
  ELSE
    RETURN QUERY SELECT reader_enter(r.id, sess), r.back;
  END IF;
END $$;

-- Whose link this is, to show on the page with the button.
CREATE FUNCTION blog_sign_in_look(ws TEXT, link TEXT) RETURNS TEXT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT email FROM reader_sign_ins WHERE workspace_id = ws AND link_hash = link AND used_at IS NULL AND sent_at > now() - interval '20 minutes' AND accounts_on(ws)
$$;

CREATE FUNCTION blog_sign_in_link(ws TEXT, link TEXT, sess TEXT) RETURNS TABLE (said TEXT, goes TEXT)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE r reader_sign_ins;
BEGIN
  SELECT * INTO r FROM reader_sign_ins WHERE workspace_id = ws AND link_hash = link AND used_at IS NULL AND sent_at > now() - interval '20 minutes' FOR UPDATE;
  IF r.id IS NULL OR NOT accounts_on(ws) THEN
    RETURN QUERY SELECT 'gone'::TEXT, ''::TEXT;
  ELSE
    RETURN QUERY SELECT reader_enter(r.id, sess), r.back;
  END IF;
END $$;

-- Who is signed in. Using the blog keeps the session alive.
CREATE FUNCTION blog_reader(ws TEXT, sess TEXT) RETURNS TABLE (email TEXT, name TEXT, keys TEXT[], viewer BOOLEAN)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE sub BIGINT := reader_of(ws, sess, false);
BEGIN
  IF sub IS NULL THEN RETURN; END IF;
  UPDATE reader_sessions s SET seen_at = now(), expires_at = now() + interval '90 days' WHERE s.hash = sess AND NOT s.viewer AND s.seen_at < now() - interval '1 day';
  IF FOUND THEN
    UPDATE newsletter_subscribers SET seen_at = now() WHERE id = sub;
  END IF;
  RETURN QUERY SELECT n.email, n.name, reader_keys(sub), s.viewer FROM newsletter_subscribers n, reader_sessions s WHERE n.id = sub AND s.hash = sess;
END $$;

CREATE FUNCTION blog_sign_out(ws TEXT, sess TEXT, everywhere BOOLEAN) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF everywhere THEN
    DELETE FROM reader_sessions WHERE subscriber_id = reader_of(ws, sess, true) AND NOT viewer;
  END IF;
  DELETE FROM reader_sessions WHERE workspace_id = ws AND hash = sess;
END $$;

-- The reader's own page.
CREATE FUNCTION blog_account(ws TEXT, sess TEXT) RETURNS JSONB
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT jsonb_build_object('email', s.email, 'name', s.name, 'since', s.account_at, 'replies', s.tell_replies,
    'letters', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', n.id, 'name', n.name, 'about', n.about,
        'chosen', s.status = 'active' AND m.subscriber_id IS NOT NULL) ORDER BY n.main DESC, n.id)
      FROM newsletters n LEFT JOIN newsletter_members m ON m.newsletter_id = n.id AND m.subscriber_id = s.id
      WHERE n.workspace_id = ws AND (n.offered OR n.main OR m.subscriber_id IS NOT NULL)), '[]'),
    'fields', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', f.id, 'name', f.name, 'kind', f.kind, 'value', COALESCE(a.value, '')) ORDER BY f.id)
      FROM reader_fields f LEFT JOIN reader_answers a ON a.field_id = f.id AND a.subscriber_id = s.id WHERE f.workspace_id = ws AND f.asked), '[]'))
  FROM newsletter_subscribers s WHERE s.id = reader_of(ws, sess, false)
$$;

-- answers is an object of field ids to words; an empty answer removes it.
CREATE FUNCTION blog_account_save(ws TEXT, sess TEXT, who TEXT, wanted BIGINT[], answers JSONB, tell BOOLEAN) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  sub BIGINT := reader_of(ws, sess, true);
  s newsletter_subscribers;
BEGIN
  SELECT * INTO s FROM newsletter_subscribers WHERE id = sub FOR UPDATE;
  IF s.id IS NULL THEN RETURN false; END IF;
  UPDATE newsletter_subscribers SET name = left(who, 80), tell_replies = tell WHERE id = sub;
  IF cardinality(wanted) > 0 OR s.status = 'active' THEN
    -- Signing in proved the address, as the link in a confirmation would.
    UPDATE newsletter_subscribers SET status = 'unsubscribed', confirm_due = false WHERE id = sub AND status = 'pending';
    PERFORM blog_choose(ws, s.token, wanted, who);
  END IF;
  DELETE FROM reader_answers a USING reader_fields f WHERE a.subscriber_id = sub AND f.id = a.field_id AND f.asked;
  INSERT INTO reader_answers (field_id, subscriber_id, value)
    SELECT f.id, sub, left(btrim(answers ->> f.id::text), 300) FROM reader_fields f
    WHERE f.workspace_id = ws AND f.asked AND btrim(COALESCE(answers ->> f.id::text, '')) <> '';
  RETURN true;
END $$;

-- Takes a comment back. If somebody answered it, an empty place stays.
CREATE FUNCTION comment_take_back(c BIGINT) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE above BIGINT;
BEGIN
  IF EXISTS (SELECT 1 FROM comments WHERE parent_id = c) THEN
    UPDATE comments SET gone = true, name = 'Deleted', body = '', reply = '', subscriber_id = NULL, pinned = false, tell_due = false, reply_tell_due = false WHERE id = c;
    DELETE FROM comment_likes WHERE comment_id = c;
    DELETE FROM comment_reports WHERE comment_id = c;
    RETURN;
  END IF;
  DELETE FROM comments WHERE id = c RETURNING parent_id INTO above;
  -- An empty place with nothing left under it has no use.
  DELETE FROM comments p WHERE p.id = above AND p.gone AND NOT EXISTS (SELECT 1 FROM comments k WHERE k.parent_id = p.id);
END $$;

-- Deletes the reader with their comments, for good.
CREATE FUNCTION blog_account_delete(ws TEXT, sess TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  sub BIGINT := reader_of(ws, sess, true);
  c BIGINT;
BEGIN
  IF sub IS NULL THEN RETURN false; END IF;
  FOR c IN SELECT id FROM comments WHERE subscriber_id = sub ORDER BY parent_id NULLS LAST, id LOOP
    PERFORM comment_take_back(c);
  END LOOP;
  DELETE FROM reader_sign_ins r USING newsletter_subscribers s WHERE s.id = sub AND r.workspace_id = ws AND r.email = s.email;
  DELETE FROM newsletter_subscribers WHERE id = sub;
  RETURN true;
END $$;

-- Stops the emails about replies, by the link in one.
CREATE FUNCTION blog_quiet(ws TEXT, tok TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  UPDATE newsletter_subscribers SET tell_replies = false WHERE workspace_id = ws AND token = tok;
  RETURN FOUND;
END $$;

-- Whether a reader (NULL: not signed in) may read all of a live post.
CREATE FUNCTION reader_may(ws TEXT, post TEXT, who BIGINT) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT EXISTS (SELECT 1 FROM owned_blog_posts p LEFT JOIN owned_blog_members m ON m.workspace_id = p.workspace_id AND m.post_id = p.id
    WHERE p.workspace_id = ws AND p.id = post AND p.removed_at IS NULL
      AND (m.post_id IS NULL OR m.access = '{}' OR EXISTS (SELECT 1 FROM unnest(m.access) a WHERE lower(a) = ANY(reader_keys(who)))))
$$;

-- A signed-in reader's version of a post. No row: it is the same for everybody.
CREATE FUNCTION blog_read(ws TEXT, post TEXT, sess TEXT) RETURNS TABLE (lead TEXT, rest TEXT, may BOOLEAN)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT m.lead, CASE WHEN x.may THEN m.rest ELSE '' END, x.may
  FROM (SELECT reader_of(ws, sess, false) AS sub) r, owned_blog_members m, LATERAL (SELECT reader_may(ws, post, r.sub) AS may) x
  WHERE r.sub IS NOT NULL AND m.workspace_id = ws AND m.post_id = post
    AND EXISTS (SELECT 1 FROM owned_blog_posts p WHERE p.workspace_id = ws AND p.id = post AND p.removed_at IS NULL)
$$;

-- The post a gift link opens, all of it.
CREATE FUNCTION blog_gift(ws TEXT, gift TEXT) RETURNS TABLE (slug TEXT, lead TEXT, rest TEXT, access TEXT[])
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE at TEXT;
BEGIN
  UPDATE gift_links g SET opens = g.opens + 1 FROM owned_blog_posts p
    WHERE g.workspace_id = ws AND g.token_hash = gift AND p.workspace_id = ws AND p.id = g.post_id AND p.removed_at IS NULL RETURNING g.post_id INTO at;
  RETURN QUERY SELECT p.slug, COALESCE(m.lead, ''), COALESCE(m.rest, ''), COALESCE(m.access, '{}') FROM owned_blog_posts p LEFT JOIN owned_blog_members m ON m.workspace_id = p.workspace_id AND m.post_id = p.id
    WHERE p.workspace_id = ws AND p.id = at;
END $$;

-- Who may comment: site_keys 'comments' is 'on' for anyone, 'members', or
-- 'label:name'. Anything else: comments are closed.
CREATE FUNCTION comment_open(ws TEXT, who BIGINT) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT EXISTS (SELECT 1 FROM site_keys WHERE workspace_id = ws AND name = 'comments' AND (value = 'on' OR lower(value) = ANY(reader_keys(who))))
$$;

CREATE FUNCTION comment_trusted(ws TEXT, who BIGINT) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT who IS NOT NULL AND EXISTS (SELECT 1 FROM site_keys WHERE workspace_id = ws AND name = 'comments_trust' AND value = 'on')
$$;

-- The comments under a post, for whoever may read it. A reader also sees their
-- own that still wait.
CREATE FUNCTION blog_thread(ws TEXT, post TEXT, sess TEXT)
RETURNS TABLE (id BIGINT, parent BIGINT, name TEXT, body TEXT, reply TEXT, created_at TIMESTAMPTZ, likes BIGINT,
  pinned BOOLEAN, gone BOOLEAN, edited BOOLEAN, waiting BOOLEAN, mine BOOLEAN, liked BOOLEAN, member BOOLEAN)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT c.id, COALESCE(c.parent_id, 0), c.name, c.body, c.reply, c.created_at, (SELECT count(*) FROM comment_likes l WHERE l.comment_id = c.id),
    c.pinned, c.gone, c.edited_at IS NOT NULL, NOT c.approved, COALESCE(c.subscriber_id = r.sub, false),
    EXISTS (SELECT 1 FROM comment_likes l WHERE l.comment_id = c.id AND l.subscriber_id = r.sub), c.subscriber_id IS NOT NULL
  FROM (SELECT reader_of(ws, sess, false) AS sub) r, comments c
  WHERE c.workspace_id = ws AND c.post_id = post AND (c.approved OR c.subscriber_id = r.sub) AND reader_may(ws, post, r.sub)
  ORDER BY c.created_at, c.id LIMIT 1000
$$;

-- Adds a comment, or a reply to one. Answers 'shown', 'waiting', 'no' (not
-- allowed) or 'full'. The limits of blog_comment hold, and 20 an hour for a member.
CREATE FUNCTION blog_say(ws TEXT, post TEXT, sess TEXT, above BIGINT, who TEXT, words TEXT) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  sub BIGINT := reader_of(ws, sess, true);
  top BIGINT;
  answered BIGINT;
  called TEXT := who;
  known TEXT;
BEGIN
  -- A session that has ended, or one that only looks, must not pass for a guest.
  IF sess <> '' AND sub IS NULL OR NOT comment_open(ws, sub) OR NOT reader_may(ws, post, sub) THEN RETURN 'no'; END IF;
  IF above <> 0 THEN
    SELECT COALESCE(c.parent_id, c.id), c.subscriber_id INTO top, answered FROM comments c
      WHERE c.id = above AND c.workspace_id = ws AND c.post_id = post AND c.approved AND NOT c.gone;
    IF top IS NULL THEN RETURN 'no'; END IF;
  END IF;
  IF (SELECT count(*) FROM comments c WHERE c.workspace_id = ws AND c.created_at > now() - interval '1 hour') >= 100
     OR (SELECT count(*) FROM comments c WHERE c.workspace_id = ws AND NOT c.approved) >= 500
     OR sub IS NOT NULL AND (SELECT count(*) FROM comments c WHERE c.subscriber_id = sub AND c.created_at > now() - interval '1 hour') >= 20 THEN
    RETURN 'full';
  END IF;
  IF sub IS NOT NULL THEN -- a member comments under the name in their account
    SELECT s.name INTO known FROM newsletter_subscribers s WHERE s.id = sub;
    IF known <> '' THEN
      called := left(known, 60);
    ELSE
      UPDATE newsletter_subscribers SET name = left(who, 80) WHERE id = sub;
    END IF;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM comments c WHERE c.workspace_id = ws AND c.post_id = post AND c.body = words AND c.parent_id IS NOT DISTINCT FROM top) THEN
    INSERT INTO comments (workspace_id, post_id, name, body, subscriber_id, parent_id, answers_id, approved, tell_due)
      VALUES (ws, post, called, words, sub, top, NULLIF(above, 0), comment_trusted(ws, sub), answered IS NOT NULL AND answered IS DISTINCT FROM sub);
  END IF;
  RETURN CASE WHEN comment_trusted(ws, sub) THEN 'shown' ELSE 'waiting' END;
END $$;

-- What a member does with a comment. Answers 'ok', 'waiting' (an edit the owner
-- must read first) or 'no'.
CREATE FUNCTION blog_comment_act(ws TEXT, sess TEXT, c BIGINT, act TEXT, words TEXT) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  sub BIGINT := reader_of(ws, sess, true);
  k comments;
BEGIN
  SELECT * INTO k FROM comments WHERE id = c AND workspace_id = ws AND NOT gone FOR UPDATE;
  IF sub IS NULL OR k.id IS NULL OR NOT reader_may(ws, k.post_id, sub) THEN RETURN 'no'; END IF;
  -- Taking words back works even where comments are closed.
  IF act = 'delete' AND k.subscriber_id = sub THEN
    PERFORM comment_take_back(c);
    RETURN 'ok';
  END IF;
  IF NOT comment_open(ws, sub) THEN RETURN 'no'; END IF;
  IF act = 'edit' AND k.subscriber_id = sub THEN
    UPDATE comments SET body = words, edited_at = now(), approved = comment_trusted(ws, sub) WHERE id = c AND body <> words;
    RETURN CASE WHEN (SELECT approved FROM comments WHERE id = c) THEN 'ok' ELSE 'waiting' END;
  END IF;
  IF NOT k.approved THEN RETURN 'no'; END IF;
  IF act = 'like' THEN
    INSERT INTO comment_likes (comment_id, subscriber_id) VALUES (c, sub) ON CONFLICT DO NOTHING;
  ELSIF act = 'unlike' THEN
    DELETE FROM comment_likes WHERE comment_id = c AND subscriber_id = sub;
  ELSIF act = 'report' AND k.subscriber_id IS DISTINCT FROM sub THEN
    INSERT INTO comment_reports (comment_id, subscriber_id) VALUES (c, sub) ON CONFLICT DO NOTHING;
  ELSE
    RETURN 'no';
  END IF;
  RETURN 'ok';
END $$;

-- The process of the version before this one may still be running: what it shows
-- must not include comments on posts it cannot check.
CREATE OR REPLACE FUNCTION blog_comments(ws TEXT, post TEXT)
RETURNS TABLE (name TEXT, body TEXT, reply TEXT, created_at TIMESTAMPTZ)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT c.name, c.body, c.reply, c.created_at FROM comments c
  WHERE c.workspace_id = ws AND c.post_id = post AND c.approved AND NOT c.gone AND reader_may(ws, post, NULL)
  ORDER BY c.created_at, c.id LIMIT 500
$$;

CREATE FUNCTION blog_visit(ws TEXT, who BYTEA, at TEXT, came TEXT, land TEXT, dev TEXT, signed_in BOOLEAN) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  PERFORM blog_visit(ws, who, at, came, land, dev);
  UPDATE visits SET member = true WHERE signed_in AND workspace_id = ws AND day = (now() AT TIME ZONE 'UTC')::date AND visitor = who AND path = at AND NOT member;
END $$;

REVOKE ALL ON FUNCTION newsletter_label_renamed(), reader_keys(BIGINT), accounts_on(TEXT), reader_of(TEXT, TEXT, BOOLEAN), reader_enter(BIGINT, TEXT),
  comment_take_back(BIGINT), reader_may(TEXT, TEXT, BIGINT), comment_open(TEXT, BIGINT), comment_trusted(TEXT, BIGINT),
  blog_sign_in_ask(TEXT, TEXT, TEXT, TEXT), blog_sign_in_code(TEXT, TEXT, TEXT, TEXT), blog_sign_in_look(TEXT, TEXT), blog_sign_in_link(TEXT, TEXT, TEXT),
  blog_reader(TEXT, TEXT), blog_sign_out(TEXT, TEXT, BOOLEAN), blog_account(TEXT, TEXT), blog_account_save(TEXT, TEXT, TEXT, BIGINT[], JSONB, BOOLEAN),
  blog_account_delete(TEXT, TEXT), blog_quiet(TEXT, TEXT), blog_read(TEXT, TEXT, TEXT), blog_gift(TEXT, TEXT), blog_thread(TEXT, TEXT, TEXT),
  blog_say(TEXT, TEXT, TEXT, BIGINT, TEXT, TEXT), blog_comment_act(TEXT, TEXT, BIGINT, TEXT, TEXT),
  blog_visit(TEXT, BYTEA, TEXT, TEXT, TEXT, TEXT, BOOLEAN) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION reader_keys(BIGINT), comment_take_back(BIGINT) TO hci_runtime;
GRANT EXECUTE ON FUNCTION blog_sign_in_ask(TEXT, TEXT, TEXT, TEXT), blog_sign_in_code(TEXT, TEXT, TEXT, TEXT), blog_sign_in_look(TEXT, TEXT),
  blog_sign_in_link(TEXT, TEXT, TEXT), blog_reader(TEXT, TEXT), blog_sign_out(TEXT, TEXT, BOOLEAN), blog_account(TEXT, TEXT),
  blog_account_save(TEXT, TEXT, TEXT, BIGINT[], JSONB, BOOLEAN), blog_account_delete(TEXT, TEXT), blog_quiet(TEXT, TEXT), blog_read(TEXT, TEXT, TEXT),
  blog_gift(TEXT, TEXT), blog_thread(TEXT, TEXT, TEXT), blog_say(TEXT, TEXT, TEXT, BIGINT, TEXT, TEXT), blog_comment_act(TEXT, TEXT, BIGINT, TEXT, TEXT),
  blog_visit(TEXT, BYTEA, TEXT, TEXT, TEXT, TEXT, BOOLEAN) TO hci_blog;
