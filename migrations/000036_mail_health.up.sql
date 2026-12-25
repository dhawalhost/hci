-- Whether email leaves this server. Everybody shares one mail server, so this is
-- one row and holds nothing of a workspace.
CREATE TABLE mail_health (
  single BOOLEAN PRIMARY KEY DEFAULT true CHECK (single),
  worked_at TIMESTAMPTZ,
  failing_since TIMESTAMPTZ, -- NULL: the last email went out
  failed_at TIMESTAMPTZ,
  kind TEXT NOT NULL DEFAULT '' CHECK (kind IN ('','reach','login','sender','refused')),
  said TEXT NOT NULL DEFAULT '' CHECK (char_length(said) <= 200) -- the server's words, without addresses
);
INSERT INTO mail_health DEFAULT VALUES;
GRANT SELECT, UPDATE ON mail_health TO hci_runtime;

-- Given up on because of the mail server, not because of the reader. These can be
-- tried again once it works.
ALTER TABLE newsletter_subscribers ADD COLUMN confirm_failed BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE newsletter_deliveries ADD COLUMN undelivered BOOLEAN NOT NULL DEFAULT false;
UPDATE newsletter_subscribers SET confirm_failed = true WHERE status = 'pending' AND NOT confirm_due AND confirm_attempts >= 3;
