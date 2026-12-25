-- AI apps that somebody let in from the app itself, by signing in here (OAuth).
-- They may only read posts, save drafts and ask for them to be published.
CREATE TABLE assistants (
  id CHAR(26) PRIMARY KEY CHECK (id ~ '^[0-7][0-9A-HJKMNP-TV-Z]{25}$'),
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60), -- what the app calls itself
  client_id TEXT NOT NULL CHECK (char_length(client_id) BETWEEN 1 AND 4000),
  host TEXT NOT NULL CHECK (char_length(host) BETWEEN 1 AND 255), -- where the answer was sent, which says more than the name
  scopes TEXT[] NOT NULL CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['read','write']),
  created_by TEXT NOT NULL, -- the address of who let it in: it works while they may do that
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  used_at TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ
);
CREATE INDEX assistants_workspace_idx ON assistants (workspace_id, id);

-- Its codes and tokens, as hashes. A spent one is kept until it would have ended
-- anyway: seeing it again means that somebody copied it.
CREATE TABLE assistant_tokens (
  hash TEXT PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
  assistant_id CHAR(26) NOT NULL REFERENCES assistants(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('code','access','refresh')),
  redirect_uri TEXT NOT NULL DEFAULT '',
  challenge TEXT NOT NULL DEFAULT '',
  expires_at TIMESTAMPTZ NOT NULL,
  spent_at TIMESTAMPTZ,
  CHECK (kind <> 'code' OR (redirect_uri <> '' AND challenge <> ''))
);
CREATE INDEX assistant_tokens_assistant_idx ON assistant_tokens (assistant_id);
CREATE INDEX assistant_tokens_expires_idx ON assistant_tokens (expires_at);

GRANT SELECT, INSERT ON assistants TO hci_runtime;
GRANT UPDATE (used_at, revoked_at) ON assistants TO hci_runtime;
GRANT SELECT, INSERT, DELETE ON assistant_tokens TO hci_runtime;
GRANT UPDATE (spent_at) ON assistant_tokens TO hci_runtime;
