-- Newsletters the owner designs, labels and saved groups of subscribers, emails
-- that follow a sign-up by themselves, and posts that go out only by email.

CREATE TABLE newsletters (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
  about TEXT NOT NULL DEFAULT '',
  main BOOLEAN NOT NULL DEFAULT false,   -- the one everybody gets on signing up
  offered BOOLEAN NOT NULL DEFAULT true, -- readers can choose it
  from_name TEXT NOT NULL DEFAULT '',
  reply_to TEXT NOT NULL DEFAULT '',
  design JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id)
);
CREATE UNIQUE INDEX newsletters_main_uq ON newsletters (workspace_id) WHERE main;

ALTER TABLE newsletter_subscribers
  ADD COLUMN name TEXT NOT NULL DEFAULT '' CHECK (char_length(name) <= 80),
  ADD COLUMN imported BOOLEAN NOT NULL DEFAULT false, -- added by the owner, who said these people had agreed
  ADD COLUMN consent TEXT NOT NULL DEFAULT '';        -- where the owner said they agreed

-- Who gets which newsletter. It counts only while the subscriber is active.
CREATE TABLE newsletter_members (
  newsletter_id BIGINT NOT NULL REFERENCES newsletters(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  added_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (newsletter_id, subscriber_id)
);
CREATE INDEX newsletter_members_who_idx ON newsletter_members (subscriber_id);

INSERT INTO newsletters (workspace_id, name, main) SELECT id, 'New posts', true FROM workspaces;
INSERT INTO newsletter_members (newsletter_id, subscriber_id)
  SELECT n.id, s.id FROM newsletter_subscribers s JOIN newsletters n ON n.workspace_id = s.workspace_id AND n.main;

-- The main newsletter always exists, and everyone who signs up gets it.
CREATE FUNCTION newsletter_main(ws TEXT) RETURNS BIGINT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE found_id BIGINT;
BEGIN
  SELECT id INTO found_id FROM newsletters WHERE workspace_id = ws AND main;
  IF found_id IS NULL THEN
    INSERT INTO newsletters (workspace_id, name, main) VALUES (ws, 'New posts', true)
    ON CONFLICT (workspace_id) WHERE main DO UPDATE SET main = true RETURNING id INTO found_id;
  END IF;
  RETURN found_id;
END $$;

CREATE FUNCTION newsletter_join_main() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  INSERT INTO newsletter_members (newsletter_id, subscriber_id) VALUES (newsletter_main(NEW.workspace_id), NEW.id) ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;
CREATE TRIGGER newsletter_join_main AFTER INSERT ON newsletter_subscribers
  FOR EACH ROW EXECUTE FUNCTION newsletter_join_main();

CREATE TABLE newsletter_labels (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  -- A sign-up form may add it. Others are only the owner's to give.
  by_form BOOLEAN NOT NULL DEFAULT false,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX newsletter_labels_name_uq ON newsletter_labels (workspace_id, lower(name));

CREATE TABLE newsletter_labelled (
  label_id BIGINT NOT NULL REFERENCES newsletter_labels(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  imported BOOLEAN NOT NULL DEFAULT false, -- came with an import: starts no automation
  added_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (label_id, subscriber_id)
);
CREATE INDEX newsletter_labelled_who_idx ON newsletter_labelled (subscriber_id);

-- A saved filter over the subscriber list.
CREATE TABLE newsletter_segments (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  filter JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- An issue now keeps what was sent. A post sent only by email is not on the
-- blog, so its post_id is the post's own id.
ALTER TABLE newsletter_issues
  DROP CONSTRAINT newsletter_issues_workspace_id_post_id_fkey,
  ADD COLUMN asset_id CHAR(26),
  ADD COLUMN newsletter_id BIGINT REFERENCES newsletters(id) ON DELETE SET NULL,
  ADD COLUMN on_blog BOOLEAN NOT NULL DEFAULT true,
  ADD COLUMN audience TEXT NOT NULL DEFAULT '', -- the group's name, for the record
  ADD COLUMN subject TEXT,
  ADD COLUMN title TEXT,
  ADD COLUMN description TEXT,
  ADD COLUMN html TEXT;
CREATE UNIQUE INDEX newsletter_issues_asset_uq ON newsletter_issues (workspace_id, asset_id);
GRANT UPDATE ON newsletter_links TO hci_runtime;
-- An automation's emails count their clicks too. Their post_id is the step's id.
ALTER TABLE newsletter_links DROP CONSTRAINT newsletter_links_workspace_id_post_id_fkey;

-- How a scheduled post is emailed. Without places it goes out only by email.
ALTER TABLE scheduled_posts
  DROP CONSTRAINT scheduled_posts_destinations_check,
  ADD COLUMN mail JSONB NOT NULL DEFAULT '{}',
  ADD CONSTRAINT scheduled_posts_goes_somewhere CHECK (cardinality(destinations) > 0 OR email);

CREATE TABLE newsletter_feedback (
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  more BOOLEAN NOT NULL,
  at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, post_id, subscriber_id),
  FOREIGN KEY (workspace_id, post_id) REFERENCES newsletter_issues (workspace_id, post_id)
);

-- Emails to the owner: tests, sent by the worker because only it has the mail account.
CREATE TABLE newsletter_tests (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  message JSONB NOT NULL,
  attempts INT NOT NULL DEFAULT 0,
  next_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  done_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Emails that follow by themselves once somebody joins or is given a label.
CREATE TABLE newsletter_automations (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
  starts TEXT NOT NULL CHECK (starts IN ('joined','label')),
  newsletter_id BIGINT REFERENCES newsletters(id) ON DELETE CASCADE,
  label_id BIGINT REFERENCES newsletter_labels(id) ON DELETE CASCADE,
  -- Null while it is off. Only what happens after this moment starts it.
  on_since TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK ((starts = 'label') = (label_id IS NOT NULL))
);
CREATE TABLE newsletter_steps (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  automation_id BIGINT NOT NULL REFERENCES newsletter_automations(id) ON DELETE CASCADE,
  position INT NOT NULL,
  wait_hours INT NOT NULL DEFAULT 0 CHECK (wait_hours BETWEEN 0 AND 8760),
  does TEXT NOT NULL CHECK (does IN ('email','label')),
  subject TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  label_id BIGINT REFERENCES newsletter_labels(id) ON DELETE CASCADE,
  UNIQUE (automation_id, position) DEFERRABLE INITIALLY IMMEDIATE
);
CREATE TABLE newsletter_runs (
  automation_id BIGINT NOT NULL REFERENCES newsletter_automations(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  position INT NOT NULL DEFAULT 0, -- the last step done
  state TEXT NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting','sending','done','left')),
  attempts INT NOT NULL DEFAULT 0,
  next_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (automation_id, subscriber_id)
);
CREATE INDEX newsletter_runs_due_idx ON newsletter_runs (next_at) WHERE state IN ('waiting','sending');
CREATE TABLE newsletter_step_sends (
  step_id CHAR(26) NOT NULL REFERENCES newsletter_steps(id) ON DELETE CASCADE,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  ok BOOLEAN NOT NULL,
  at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (step_id, subscriber_id)
);

-- Choices about sign-ups and alerts. Private: the public process reads other
-- settings from site_keys, but the owner's address is not for it.
CREATE TABLE newsletter_settings (
  workspace_id CHAR(26) PRIMARY KEY REFERENCES workspaces(id),
  ask_name BOOLEAN NOT NULL DEFAULT false,
  blocked_domains TEXT NOT NULL DEFAULT '', -- one a line
  alert_to TEXT NOT NULL DEFAULT '',
  comments_told TIMESTAMPTZ,  -- null: no email about comments
  sign_ups_told TIMESTAMPTZ,  -- null: no email about new subscribers
  alerted_at TIMESTAMPTZ
);

GRANT SELECT, INSERT, UPDATE, DELETE ON newsletters, newsletter_members, newsletter_labels, newsletter_labelled, newsletter_segments,
  newsletter_tests, newsletter_automations, newsletter_steps, newsletter_runs, newsletter_step_sends, newsletter_settings TO hci_runtime;
GRANT SELECT ON newsletter_feedback TO hci_runtime;
GRANT EXECUTE ON FUNCTION newsletter_main(TEXT) TO hci_runtime;

-- The public process still cannot read addresses. What it may do:

-- The newsletters a reader can choose from.
CREATE FUNCTION blog_newsletters(ws TEXT) RETURNS TABLE (id BIGINT, name TEXT, about TEXT, main BOOLEAN, ask_name BOOLEAN)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT n.id, n.name, n.about, n.main, COALESCE((SELECT t.ask_name FROM newsletter_settings t WHERE t.workspace_id = ws), false) FROM newsletters n WHERE n.workspace_id = ws AND (n.offered OR n.main) ORDER BY n.main DESC, n.id LIMIT 20
$$;

-- Sign up, with a name, a choice of newsletters and a form's label. Domains the
-- owner blocked are dropped without saying so. None of it touches somebody who
-- is already subscribed: anyone can type anyone's address.
CREATE FUNCTION blog_sign_up(ws TEXT, addr TEXT, tok TEXT, who TEXT, wanted BIGINT[], tag TEXT) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE sub BIGINT;
BEGIN
  IF EXISTS (SELECT 1 FROM newsletter_settings k, regexp_split_to_table(k.blocked_domains, '\s+') d
      WHERE k.workspace_id = ws AND d <> '' AND right('.' || split_part(addr, '@', 2), char_length(d) + 1) = '.' || d) THEN
    RETURN;
  END IF;
  PERFORM blog_subscribe(ws, addr, tok);
  SELECT id INTO sub FROM newsletter_subscribers WHERE workspace_id = ws AND email = addr AND status = 'pending' FOR UPDATE;
  IF sub IS NULL THEN RETURN; END IF;
  UPDATE newsletter_subscribers SET name = left(who, 80) WHERE id = sub AND who <> '';
  IF cardinality(wanted) > 0 THEN
    DELETE FROM newsletter_members WHERE subscriber_id = sub AND newsletter_id <> ALL(wanted);
    INSERT INTO newsletter_members (newsletter_id, subscriber_id)
      SELECT n.id, sub FROM newsletters n WHERE n.workspace_id = ws AND n.id = ANY(wanted) AND (n.offered OR n.main) ON CONFLICT DO NOTHING;
  END IF;
  -- Coming back after leaving everything, or a choice of nothing we know.
  IF NOT EXISTS (SELECT 1 FROM newsletter_members WHERE subscriber_id = sub) THEN
    INSERT INTO newsletter_members (newsletter_id, subscriber_id) VALUES (newsletter_main(ws), sub);
  END IF;
  INSERT INTO newsletter_labelled (label_id, subscriber_id)
    SELECT l.id, sub FROM newsletter_labels l WHERE l.workspace_id = ws AND lower(l.name) = lower(tag) AND l.by_form ON CONFLICT DO NOTHING;
END $$;

-- What the holder of an email's link gets, to change it.
CREATE FUNCTION blog_choices(ws TEXT, tok TEXT) RETURNS TABLE (id BIGINT, name TEXT, about TEXT, chosen BOOLEAN, who TEXT)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
  SELECT n.id, n.name, n.about, s.status = 'active' AND m.subscriber_id IS NOT NULL, s.name
  FROM newsletter_subscribers s JOIN newsletters n ON n.workspace_id = s.workspace_id
  LEFT JOIN newsletter_members m ON m.newsletter_id = n.id AND m.subscriber_id = s.id
  WHERE s.workspace_id = ws AND s.token = tok AND s.status IN ('active','unsubscribed')
    AND (n.offered OR n.main OR m.subscriber_id IS NOT NULL) ORDER BY n.main DESC, n.id
$$;

-- Whoever holds the link has shown the address is theirs, so choosing something
-- also subscribes them again. Choosing nothing unsubscribes.
CREATE FUNCTION blog_choose(ws TEXT, tok TEXT, wanted BIGINT[], who TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE sub BIGINT;
BEGIN
  SELECT id INTO sub FROM newsletter_subscribers WHERE workspace_id = ws AND token = tok AND status IN ('active','unsubscribed') FOR UPDATE;
  IF sub IS NULL THEN RETURN false; END IF;
  UPDATE newsletter_subscribers SET name = left(who, 80) WHERE id = sub;
  DELETE FROM newsletter_members WHERE subscriber_id = sub AND newsletter_id <> ALL(wanted);
  INSERT INTO newsletter_members (newsletter_id, subscriber_id)
    SELECT n.id, sub FROM newsletters n WHERE n.workspace_id = ws AND n.id = ANY(wanted) AND (n.offered OR n.main) ON CONFLICT DO NOTHING;
  IF NOT EXISTS (SELECT 1 FROM newsletter_members WHERE subscriber_id = sub) THEN
    RETURN blog_unsubscribe(ws, tok);
  END IF;
  UPDATE newsletter_subscribers SET status = 'active', left_at = NULL,
    confirmed_at = CASE WHEN status = 'unsubscribed' THEN now() ELSE confirmed_at END WHERE id = sub;
  UPDATE newsletter_deliveries d SET state = 'failed' FROM newsletter_issues i
    WHERE d.subscriber_id = sub AND d.state = 'queued' AND i.workspace_id = d.workspace_id AND i.post_id = d.post_id
      AND i.newsletter_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM newsletter_members m WHERE m.newsletter_id = i.newsletter_id AND m.subscriber_id = sub);
  RETURN true;
END $$;

-- The unsubscribe button in one newsletter's email leaves that one. When it was
-- the last, the address is unsubscribed.
CREATE FUNCTION blog_leave(ws TEXT, tok TEXT, letter BIGINT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE sub BIGINT;
BEGIN
  SELECT id INTO sub FROM newsletter_subscribers WHERE workspace_id = ws AND token = tok FOR UPDATE;
  IF sub IS NULL THEN RETURN false; END IF;
  DELETE FROM newsletter_members WHERE subscriber_id = sub AND newsletter_id = letter;
  IF NOT EXISTS (SELECT 1 FROM newsletter_members WHERE subscriber_id = sub) THEN
    RETURN blog_unsubscribe(ws, tok);
  END IF;
  UPDATE newsletter_deliveries d SET state = 'failed' FROM newsletter_issues i
    WHERE d.subscriber_id = sub AND d.state = 'queued' AND i.workspace_id = d.workspace_id AND i.post_id = d.post_id AND i.newsletter_id = letter;
  RETURN true;
END $$;

-- One answer per subscriber and email; the last one counts.
CREATE FUNCTION blog_feedback(ws TEXT, tok TEXT, post TEXT, likes BOOLEAN) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  INSERT INTO newsletter_feedback (workspace_id, post_id, subscriber_id, more)
    SELECT d.workspace_id, d.post_id, d.subscriber_id, likes FROM newsletter_deliveries d JOIN newsletter_subscribers s ON s.id = d.subscriber_id
    WHERE d.workspace_id = ws AND d.post_id = post AND d.state = 'sent' AND s.token = tok
  ON CONFLICT (workspace_id, post_id, subscriber_id) DO UPDATE SET more = EXCLUDED.more, at = now();
  RETURN FOUND;
END $$;

REVOKE ALL ON FUNCTION newsletter_main(TEXT), newsletter_join_main(), blog_newsletters(TEXT), blog_sign_up(TEXT, TEXT, TEXT, TEXT, BIGINT[], TEXT),
  blog_choices(TEXT, TEXT), blog_choose(TEXT, TEXT, BIGINT[], TEXT), blog_leave(TEXT, TEXT, BIGINT), blog_feedback(TEXT, TEXT, TEXT, BOOLEAN) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION newsletter_main(TEXT) TO hci_runtime;
GRANT EXECUTE ON FUNCTION blog_newsletters(TEXT), blog_sign_up(TEXT, TEXT, TEXT, TEXT, BIGINT[], TEXT), blog_choices(TEXT, TEXT),
  blog_choose(TEXT, TEXT, BIGINT[], TEXT), blog_leave(TEXT, TEXT, BIGINT), blog_feedback(TEXT, TEXT, TEXT, BOOLEAN) TO hci_blog;
