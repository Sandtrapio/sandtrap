\set ON_ERROR_STOP on

-- This transition runs only under the CloudNativePG emergency identity. Role
-- creation and password reconciliation remain declarative in the Cluster spec.
ALTER DATABASE sandtrap_control OWNER TO sandtrap_migrator;
ALTER SCHEMA public OWNER TO sandtrap_migrator;
REASSIGN OWNED BY sandtrap_controller TO sandtrap_migrator;

-- Create the migration ledger before establishing default grants so it can be
-- explicitly read-only to the controller. The migration runner owns upgrades
-- from the legacy shape and all ledger writes.
CREATE TABLE IF NOT EXISTS public.schema_migrations (
    id TEXT PRIMARY KEY,
    checksum TEXT,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE public.schema_migrations OWNER TO sandtrap_migrator;

REVOKE CREATE ON SCHEMA public FROM PUBLIC;
REVOKE CONNECT, TEMPORARY ON DATABASE sandtrap_control FROM PUBLIC;
REVOKE CONNECT ON DATABASE postgres FROM PUBLIC;
REVOKE CONNECT ON DATABASE template1 FROM PUBLIC;

REVOKE ALL PRIVILEGES ON DATABASE sandtrap_control FROM sandtrap_controller;
REVOKE ALL PRIVILEGES ON SCHEMA public FROM sandtrap_controller;
REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM sandtrap_controller;
REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA public FROM sandtrap_controller;
GRANT CONNECT ON DATABASE sandtrap_control TO sandtrap_controller;
GRANT USAGE ON SCHEMA public TO sandtrap_controller;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO sandtrap_controller;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO sandtrap_controller;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER
    ON TABLE public.schema_migrations FROM sandtrap_controller;

REVOKE ALL PRIVILEGES ON DATABASE sandtrap_control FROM sandtrap_backup;
REVOKE ALL PRIVILEGES ON SCHEMA public FROM sandtrap_backup;
REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM sandtrap_backup;
REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA public FROM sandtrap_backup;
GRANT CONNECT ON DATABASE sandtrap_control TO sandtrap_backup;
GRANT USAGE ON SCHEMA public TO sandtrap_backup;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO sandtrap_backup;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO sandtrap_backup;

ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
    REVOKE ALL PRIVILEGES ON TABLES FROM sandtrap_controller, sandtrap_backup;
ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sandtrap_controller;
ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
    GRANT SELECT ON TABLES TO sandtrap_backup;
ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
    REVOKE ALL PRIVILEGES ON SEQUENCES FROM sandtrap_controller, sandtrap_backup;
ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
    GRANT USAGE, SELECT ON SEQUENCES TO sandtrap_controller;
ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
    GRANT SELECT ON SEQUENCES TO sandtrap_backup;
