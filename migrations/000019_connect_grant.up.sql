-- Some servers, CloudNativePG among them, do not let every login connect to a
-- new database. Without this the programs cannot start there.
DO $$
BEGIN
  EXECUTE format('GRANT CONNECT ON DATABASE %I TO hci_runtime, hci_blog', current_database());
END $$;
