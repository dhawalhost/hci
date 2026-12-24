-- Files other than pictures: sound, video and anything handed out to readers.
-- Small ones live here, in pieces, so one backup still covers everything. Large
-- ones go to a bucket, if the owner has set one up.
CREATE TABLE files (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  id TEXT NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'), -- random: whoever has the address can open the file
  name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
  size BIGINT NOT NULL CHECK (size > 0),
  place TEXT NOT NULL CHECK (place IN ('database','bucket')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, id)
);
CREATE TABLE file_parts (
  workspace_id CHAR(26) NOT NULL,
  file_id TEXT NOT NULL,
  n INT NOT NULL CHECK (n >= 0),
  data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 1048576),
  PRIMARY KEY (workspace_id, file_id, n),
  FOREIGN KEY (workspace_id, file_id) REFERENCES files (workspace_id, id) ON DELETE CASCADE
);
-- Sound and pictures are compressed already; trying again only costs time.
ALTER TABLE file_parts ALTER COLUMN data SET STORAGE EXTERNAL;
GRANT SELECT, INSERT, DELETE ON files, file_parts TO hci_runtime;
GRANT SELECT ON files, file_parts TO hci_blog;

-- A picture's shape, and smaller copies of it for small screens. Pictures
-- uploaded before this have neither until they are uploaded again.
ALTER TABLE media ADD COLUMN width INT CHECK (width > 0), ADD COLUMN height INT CHECK (height > 0);
CREATE TABLE media_sizes (
  workspace_id CHAR(26) NOT NULL,
  name TEXT NOT NULL,
  width INT NOT NULL CHECK (width > 0),
  content_type TEXT NOT NULL CHECK (content_type IN ('image/jpeg','image/png')),
  data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 5242880),
  PRIMARY KEY (workspace_id, name, width),
  FOREIGN KEY (workspace_id, name) REFERENCES media (workspace_id, name) ON DELETE CASCADE
);
GRANT UPDATE (width, height) ON media TO hci_runtime;
GRANT SELECT, INSERT ON media_sizes TO hci_runtime;
GRANT SELECT ON media_sizes TO hci_blog;
