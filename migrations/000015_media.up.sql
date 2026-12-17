-- Uploaded images. Kept in the database so one backup covers text and pictures,
-- and so no object store is needed to self-host. Named by content hash: the
-- same picture is stored once and its address never changes.
CREATE TABLE media (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL CHECK (name ~ '^[0-9a-f]{64}\.(jpg|png|gif)$'),
  content_type TEXT NOT NULL CHECK (content_type IN ('image/jpeg','image/png','image/gif')),
  data BYTEA NOT NULL CHECK (octet_length(data) <= 5242880),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, name)
);
GRANT SELECT, INSERT ON media TO hci_runtime;
-- The public blog serves the pictures.
GRANT SELECT ON media TO hci_blog;
