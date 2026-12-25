-- Keys for programs and assistants that use the API. The key itself is shown
-- once and never stored: only its hash is. A revoked key stays listed, so the
-- activity log keeps naming something.
CREATE TABLE api_keys (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
  hash TEXT NOT NULL UNIQUE CHECK (hash ~ '^[0-9a-f]{64}$'),
  hint TEXT NOT NULL CHECK (char_length(hint) = 4), -- its last letters, to tell keys apart
  assistant BOOLEAN NOT NULL DEFAULT false,         -- held by an AI assistant: it can never publish
  scopes TEXT[] NOT NULL CHECK (cardinality(scopes) > 0),
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  used_at TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ,
  CHECK (NOT assistant OR scopes <@ ARRAY['read','write'])
);
CREATE UNIQUE INDEX api_keys_name_uq ON api_keys (workspace_id, lower(name)) WHERE revoked_at IS NULL;
GRANT SELECT, INSERT ON api_keys TO hci_runtime;
GRANT UPDATE (used_at, revoked_at) ON api_keys TO hci_runtime;

-- More things to tell plugins and webhooks about. They go through the outbox, as
-- publishing does, but only while something listens: a busy blog that nobody
-- listens to keeps no record of its readers here.

-- An id in the same form as identity.ID: the time, then 80 random bits.
CREATE FUNCTION new_ulid() RETURNS TEXT LANGUAGE plpgsql VOLATILE AS $$
DECLARE
  letters CONSTANT TEXT := '0123456789ABCDEFGHJKMNPQRSTVWXYZ';
  ms BIGINT := floor(extract(epoch FROM clock_timestamp()) * 1000);
  noise BYTEA := sha256(uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()));
  out TEXT := '';
BEGIN
  FOR i IN 0..9 LOOP
    out := out || substr(letters, ((ms >> (45 - 5 * i)) & 31)::int + 1, 1);
  END LOOP;
  FOR i IN 0..15 LOOP
    out := out || substr(letters, (get_byte(noise, i) & 31) + 1, 1);
  END LOOP;
  RETURN out;
END $$;

-- The payload names things by id. It never holds an address, a name or a text.
CREATE FUNCTION announce(ws TEXT, what TEXT, payload JSONB) RETURNS VOID
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM plugins WHERE workspace_id = ws AND status = 'enabled' AND manifest->'events' ? what) THEN
    INSERT INTO outbox_events (id, workspace_id, aggregate_type, aggregate_id, event_type, payload, available_at, created_at)
    VALUES (new_ulid(), ws, 'site', ws, what, payload, now(), now());
  END IF;
END $$;
REVOKE EXECUTE ON FUNCTION announce(TEXT, TEXT, JSONB) FROM PUBLIC;

-- The triggers run as their owner, because the public blog may not write the outbox.
CREATE FUNCTION announce_subscriber() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    PERFORM announce(OLD.workspace_id, 'subscriber.deleted', jsonb_build_object('subscriber_id', OLD.id));
    RETURN NULL;
  END IF;
  IF NEW.status = 'active' AND (TG_OP = 'INSERT' OR OLD.status <> 'active') AND NOT NEW.imported THEN
    PERFORM announce(NEW.workspace_id, 'subscriber.confirmed', jsonb_build_object('subscriber_id', NEW.id));
  END IF;
  IF TG_OP = 'UPDATE' THEN
    IF NEW.status = 'unsubscribed' AND OLD.status = 'active' THEN
      PERFORM announce(NEW.workspace_id, 'subscriber.left', jsonb_build_object('subscriber_id', NEW.id));
    END IF;
    IF NEW.account_at IS NOT NULL AND OLD.account_at IS NULL THEN
      PERFORM announce(NEW.workspace_id, 'member.joined', jsonb_build_object('subscriber_id', NEW.id));
    END IF;
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER newsletter_subscribers_announce AFTER INSERT OR DELETE OR UPDATE OF status, account_at ON newsletter_subscribers
FOR EACH ROW EXECUTE FUNCTION announce_subscriber();

CREATE FUNCTION announce_label() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  l newsletter_labelled := COALESCE(NEW, OLD);
  ws TEXT;
BEGIN
  -- Nothing is found, and nothing said, when the subscriber was deleted: that has its own event.
  SELECT workspace_id INTO ws FROM newsletter_subscribers WHERE id = l.subscriber_id;
  IF ws IS NOT NULL AND NOT (TG_OP = 'INSERT' AND l.imported) THEN
    PERFORM announce(ws, CASE TG_OP WHEN 'INSERT' THEN 'subscriber.labelled' ELSE 'subscriber.unlabelled' END,
      jsonb_build_object('subscriber_id', l.subscriber_id, 'label_id', l.label_id));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER newsletter_labelled_announce AFTER INSERT OR DELETE ON newsletter_labelled
FOR EACH ROW EXECUTE FUNCTION announce_label();

CREATE FUNCTION announce_comment() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  c comments := COALESCE(NEW, OLD);
  body JSONB := jsonb_build_object('comment_id', c.id, 'post_id', c.post_id);
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM announce(c.workspace_id, 'comment.created', body || jsonb_build_object('approved', c.approved));
  ELSIF TG_OP = 'DELETE' THEN
    IF NOT OLD.gone THEN
      PERFORM announce(c.workspace_id, 'comment.deleted', body);
    END IF;
  ELSIF NEW.gone AND NOT OLD.gone THEN
    PERFORM announce(c.workspace_id, 'comment.deleted', body);
  ELSIF NEW.approved AND NOT OLD.approved THEN
    PERFORM announce(c.workspace_id, 'comment.approved', body);
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER comments_announce AFTER INSERT OR DELETE OR UPDATE OF approved, gone ON comments
FOR EACH ROW EXECUTE FUNCTION announce_comment();

CREATE FUNCTION announce_time() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    -- The row also goes when the post goes out; that is publication.requested's story, not a cancellation.
    IF OLD.publish_at > now() THEN
      PERFORM announce(OLD.workspace_id, 'post.unscheduled', jsonb_build_object('asset_id', OLD.asset_id));
    END IF;
  ELSIF TG_OP = 'INSERT' OR NEW.publish_at <> OLD.publish_at THEN
    PERFORM announce(NEW.workspace_id, 'post.scheduled', jsonb_build_object('asset_id', NEW.asset_id, 'revision_id', NEW.revision_id, 'publish_at', NEW.publish_at));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER scheduled_posts_announce AFTER INSERT OR DELETE OR UPDATE OF publish_at ON scheduled_posts
FOR EACH ROW EXECUTE FUNCTION announce_time();

CREATE FUNCTION announce_decision() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF OLD.status = 'pending' AND NEW.status IN ('approved', 'rejected') THEN
    PERFORM announce(NEW.workspace_id, 'publication.' || NEW.status, jsonb_build_object('request_id', NEW.id,
      'asset_id', NEW.asset_id, 'revision_id', NEW.revision_id, 'destination_id', NEW.destination_id));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER publication_requests_announce AFTER UPDATE OF status ON publication_requests
FOR EACH ROW EXECUTE FUNCTION announce_decision();

CREATE FUNCTION announce_conflict() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM announce(NEW.workspace_id, 'conflict.opened', jsonb_build_object('conflict_id', NEW.id, 'asset_id', NEW.asset_id));
  ELSIF OLD.status = 'open' AND NEW.status <> 'open' THEN
    PERFORM announce(NEW.workspace_id, 'conflict.closed', jsonb_build_object('conflict_id', NEW.id, 'asset_id', NEW.asset_id, 'status', NEW.status));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER content_conflicts_announce AFTER INSERT OR UPDATE OF status ON content_conflicts
FOR EACH ROW EXECUTE FUNCTION announce_conflict();

-- The rest are one line each: what happened, and the column that names it.
CREATE FUNCTION announce_new() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  PERFORM announce(NEW.workspace_id, TG_ARGV[0], jsonb_build_object(TG_ARGV[1], to_jsonb(NEW)->TG_ARGV[2]));
  RETURN NULL;
END $$;
CREATE TRIGGER newsletter_issues_announce AFTER INSERT ON newsletter_issues
FOR EACH ROW EXECUTE FUNCTION announce_new('newsletter.started', 'post_id', 'post_id');
CREATE TRIGGER files_announce AFTER INSERT ON files
FOR EACH ROW EXECUTE FUNCTION announce_new('file.added', 'file_id', 'id');
CREATE TRIGGER staff_announce AFTER UPDATE OF joined_at ON staff
FOR EACH ROW WHEN (OLD.joined_at IS NULL AND NEW.joined_at IS NOT NULL)
EXECUTE FUNCTION announce_new('staff.joined', 'staff_id', 'id');

-- Saving writes every part again, so only one that changed is told.
CREATE FUNCTION announce_site() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF TG_OP = 'INSERT' OR NEW.value <> OLD.value THEN
    PERFORM announce(NEW.workspace_id, 'site.changed', jsonb_build_object('part', NEW.name));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER site_keys_announce AFTER INSERT OR UPDATE OF value ON site_keys
FOR EACH ROW WHEN (NEW.name IN ('settings', 'redirects', 'theme', 'words', 'comments'))
EXECUTE FUNCTION announce_site();
