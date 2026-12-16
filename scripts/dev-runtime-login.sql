-- Run ONCE as a superuser AFTER `migrate up` (which creates role hci_runtime).
CREATE ROLE hci_app LOGIN PASSWORD 'hci_app_pw' IN ROLE hci_runtime;
