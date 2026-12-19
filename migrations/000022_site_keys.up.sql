-- Values the public blog must serve so a third party can check them, such as the
-- key a search engine fetches to trust IndexNow pings. They are public by design.
CREATE TABLE site_keys (
  workspace_id CHAR(26) NOT NULL REFERENCES workspaces(id),
  name TEXT NOT NULL,
  value TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, name)
);
GRANT SELECT ON site_keys TO hci_blog;
GRANT SELECT, INSERT, UPDATE, DELETE ON site_keys TO hci_runtime;
