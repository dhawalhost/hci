-- Email sign-up and newsletters. Readers confirm by email before receiving anything.
CREATE TABLE newsletter_subscribers (
  id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  email TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','active','unsubscribed')),
  -- In the links sent to this address. It can only confirm or unsubscribe it.
  token TEXT NOT NULL UNIQUE,
  confirm_due BOOLEAN NOT NULL DEFAULT true,
  confirm_attempts INT NOT NULL DEFAULT 0,
  confirm_sent_at TIMESTAMPTZ,
  confirmed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, email)
);

-- A post the owner chose to email, once.
CREATE TABLE newsletter_issues (
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by TEXT NOT NULL,
  PRIMARY KEY (workspace_id, post_id),
  FOREIGN KEY (workspace_id, post_id) REFERENCES owned_blog_posts (workspace_id, id)
);

CREATE TABLE newsletter_deliveries (
  workspace_id CHAR(26) NOT NULL,
  post_id CHAR(26) NOT NULL,
  subscriber_id BIGINT NOT NULL REFERENCES newsletter_subscribers(id) ON DELETE CASCADE,
  state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','sending','sent','failed')),
  attempts INT NOT NULL DEFAULT 0,
  next_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, post_id, subscriber_id),
  FOREIGN KEY (workspace_id, post_id) REFERENCES newsletter_issues (workspace_id, post_id)
);
CREATE INDEX newsletter_deliveries_due_idx ON newsletter_deliveries (next_at) WHERE state = 'queued';

GRANT SELECT, INSERT, UPDATE, DELETE ON newsletter_subscribers, newsletter_deliveries TO hci_runtime;
GRANT SELECT, INSERT ON newsletter_issues TO hci_runtime;

-- The public process cannot read addresses. It may only do these three things.
-- At most one confirmation an hour per address, and 100 new addresses an hour in all.
CREATE FUNCTION blog_subscribe(ws TEXT, addr TEXT, tok TEXT) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  IF (SELECT count(*) FROM newsletter_subscribers WHERE workspace_id = ws AND created_at > now() - interval '1 hour') < 100 THEN
    INSERT INTO newsletter_subscribers (workspace_id, email, token) VALUES (ws, addr, tok)
    ON CONFLICT (workspace_id, email) DO NOTHING;
  END IF;
  UPDATE newsletter_subscribers SET status = 'pending', confirm_due = true, confirm_attempts = 0
  WHERE workspace_id = ws AND email = addr AND status <> 'active'
    AND (confirm_sent_at IS NULL OR confirm_sent_at < now() - interval '1 hour');
END $$;

CREATE FUNCTION blog_confirm(ws TEXT, tok TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  UPDATE newsletter_subscribers SET status = 'active', confirm_due = false, confirmed_at = COALESCE(confirmed_at, now())
  WHERE workspace_id = ws AND token = tok AND status IN ('pending','active');
  RETURN FOUND;
END $$;

CREATE FUNCTION blog_unsubscribe(ws TEXT, tok TEXT) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE who BIGINT;
BEGIN
  UPDATE newsletter_subscribers SET status = 'unsubscribed', confirm_due = false
  WHERE workspace_id = ws AND token = tok RETURNING id INTO who;
  IF who IS NULL THEN
    RETURN false;
  END IF;
  UPDATE newsletter_deliveries SET state = 'failed' WHERE subscriber_id = who AND state = 'queued';
  RETURN true;
END $$;

REVOKE ALL ON FUNCTION blog_subscribe(TEXT, TEXT, TEXT), blog_confirm(TEXT, TEXT), blog_unsubscribe(TEXT, TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION blog_subscribe(TEXT, TEXT, TEXT), blog_confirm(TEXT, TEXT), blog_unsubscribe(TEXT, TEXT) TO hci_blog;
