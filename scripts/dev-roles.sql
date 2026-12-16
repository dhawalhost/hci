-- Run ONCE as a superuser against the "hci" database, BEFORE `migrate up`.
-- Separates the migration owner from the least-privilege runtime login.
CREATE ROLE hci_owner LOGIN PASSWORD 'hci_owner_pw' CREATEROLE;
GRANT ALL ON DATABASE hci TO hci_owner;
GRANT ALL ON SCHEMA public TO hci_owner;
