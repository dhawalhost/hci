-- Provider keys entered in the editor. Only ciphertext is stored (AES-256-GCM);
-- the master key lives outside the database, in HCI_SECRETS_KEY.
-- The blog role has no access.
CREATE TABLE secrets (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (name ~ '^[A-Z0-9_]{1,64}$'),
  nonce BYTEA NOT NULL CHECK (octet_length(nonce) = 12),
  ciphertext BYTEA NOT NULL CHECK (octet_length(ciphertext) <= 4096),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, name)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON secrets TO hci_runtime;
-- Only where the key is read from may change; the destination itself cannot.
GRANT UPDATE (config_ref) ON destinations TO hci_runtime;
