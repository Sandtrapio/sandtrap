\set ON_ERROR_STOP on

DO $sandtrap$
DECLARE
    candidate record;
BEGIN
    IF current_user <> 'sandtrap_controller' THEN
        RAISE EXCEPTION 'privilege check must run as sandtrap_controller';
    END IF;

    IF EXISTS (
        SELECT 1 FROM pg_roles
        WHERE rolname = current_user
          AND (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
    ) THEN
        RAISE EXCEPTION 'controller role has an administrative role attribute';
    END IF;

    IF NOT has_database_privilege(current_database(), 'CONNECT')
       OR has_database_privilege(current_database(), 'CREATE')
       OR has_database_privilege(current_database(), 'TEMP') THEN
        RAISE EXCEPTION 'controller database privileges do not match the contract';
    END IF;

    IF NOT has_schema_privilege('public', 'USAGE')
       OR has_schema_privilege('public', 'CREATE') THEN
        RAISE EXCEPTION 'controller schema privileges do not match the contract';
    END IF;

    FOR candidate IN
        SELECT format('%I.%I', n.nspname, c.relname) AS qualified_name,
               c.relname,
               pg_get_userbyid(c.relowner) AS owner_name
          FROM pg_class c
          JOIN pg_namespace n ON n.oid = c.relnamespace
         WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
    LOOP
        IF candidate.owner_name = current_user THEN
            RAISE EXCEPTION 'controller owns table %', candidate.qualified_name;
        END IF;
        IF NOT has_table_privilege(candidate.qualified_name, 'SELECT') THEN
            RAISE EXCEPTION 'controller cannot select from %', candidate.qualified_name;
        END IF;
        IF candidate.relname = 'schema_migrations' THEN
            IF has_table_privilege(candidate.qualified_name, 'INSERT')
               OR has_table_privilege(candidate.qualified_name, 'UPDATE')
               OR has_table_privilege(candidate.qualified_name, 'DELETE') THEN
                RAISE EXCEPTION 'controller can mutate the migration ledger';
            END IF;
        ELSIF NOT has_table_privilege(candidate.qualified_name, 'INSERT')
              OR NOT has_table_privilege(candidate.qualified_name, 'UPDATE')
              OR NOT has_table_privilege(candidate.qualified_name, 'DELETE') THEN
            RAISE EXCEPTION 'controller lacks required DML on %', candidate.qualified_name;
        END IF;
        IF has_table_privilege(candidate.qualified_name, 'TRUNCATE')
           OR has_table_privilege(candidate.qualified_name, 'REFERENCES')
           OR has_table_privilege(candidate.qualified_name, 'TRIGGER') THEN
            RAISE EXCEPTION 'controller has prohibited table privilege on %', candidate.qualified_name;
        END IF;
    END LOOP;

    FOR candidate IN
        SELECT format('%I.%I', n.nspname, c.relname) AS qualified_name,
               pg_get_userbyid(c.relowner) AS owner_name
          FROM pg_class c
          JOIN pg_namespace n ON n.oid = c.relnamespace
         WHERE n.nspname = 'public' AND c.relkind = 'S'
    LOOP
        IF candidate.owner_name = current_user
           OR NOT has_sequence_privilege(candidate.qualified_name, 'USAGE')
           OR NOT has_sequence_privilege(candidate.qualified_name, 'SELECT')
           OR has_sequence_privilege(candidate.qualified_name, 'UPDATE') THEN
            RAISE EXCEPTION 'controller sequence privileges do not match the contract for %', candidate.qualified_name;
        END IF;
    END LOOP;
END
$sandtrap$;

SELECT 'controller privilege contract verified' AS result;
