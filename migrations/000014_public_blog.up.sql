-- M7: public blog.
-- 1. Drift detection compares the stored HTML with the hash taken when it was
--    written, so a renderer upgrade is never mistaken for a remote edit.
ALTER TABLE owned_blog_posts ADD COLUMN html_sha256 TEXT;
UPDATE owned_blog_posts SET html_sha256 = encode(sha256(convert_to(html, 'UTF8')), 'hex');
ALTER TABLE owned_blog_posts ALTER COLUMN html_sha256 SET NOT NULL;

-- 2. The public web process can read published posts and nothing else.
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'hci_blog') THEN
    CREATE ROLE hci_blog NOLOGIN;
  END IF;
END $$;
GRANT USAGE ON SCHEMA public TO hci_blog;
GRANT SELECT ON owned_blog_posts TO hci_blog;
