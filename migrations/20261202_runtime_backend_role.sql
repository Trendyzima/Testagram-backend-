-- Provision a least-privilege Backend runtime role.
-- POSTGRES_USER remains the migration/administration owner; application services
-- must connect as testagram_app, which is NOSUPERUSER and NOBYPASSRLS.
\getenv app_password TESTAGRAM_APP_PASSWORD
SELECT length(:'app_password') >= 32
  AND :'app_password' ~ '^[A-Fa-f0-9]+'
  AND length(regexp_replace(:'app_password', '[A-Fa-f0-9]', '', 'g'))=0 AS app_password_valid \gset
\if :app_password_valid
\else
\echo 'TESTAGRAM_APP_PASSWORD must be at least 32 hexadecimal characters (generate with openssl rand -hex 32)'
\quit 1
\endif

SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') AS app_role_exists \gset
\if :app_role_exists
\else
CREATE ROLE testagram_app WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD :'app_password';
\endif
ALTER ROLE testagram_app WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD :'app_password';

SELECT format('GRANT CONNECT ON DATABASE %I TO testagram_app', current_database()) \gexec;

DO $role_safety$
DECLARE app_role OID;
BEGIN
  SELECT oid INTO app_role FROM pg_roles WHERE rolname='testagram_app';
  IF app_role IS NULL THEN
    RAISE EXCEPTION 'testagram_app role provisioning failed';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_auth_members WHERE member=app_role) THEN
    RAISE EXCEPTION 'testagram_app must not inherit privileges from any other role';
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_class
    WHERE relowner=app_role AND relkind IN ('r','p','v','m','S','f')
  ) THEN
    RAISE EXCEPTION 'testagram_app must not own database objects';
  END IF;
END;
$role_safety$;

SELECT format('GRANT CONNECT ON DATABASE %I TO testagram_app', current_database()) \gexec;

DO $grants$
DECLARE schema_name TEXT;
BEGIN
  FOR schema_name IN
    SELECT nspname FROM pg_namespace
    WHERE nspname NOT IN ('pg_catalog','information_schema')
      AND nspname NOT LIKE 'pg_toast%'
      AND nspname NOT LIKE 'pg_temp_%'
  LOOP
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO testagram_app', schema_name);
    EXECUTE format('GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA %I TO testagram_app', schema_name);
    EXECUTE format('GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA %I TO testagram_app', schema_name);
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM PUBLIC', schema_name);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM PUBLIC', schema_name);
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN
      EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM anon', schema_name);
      EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM anon', schema_name);
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN
      EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM authenticated', schema_name);
      EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM authenticated', schema_name);
    END IF;
    EXECUTE format(
      'ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I GRANT SELECT,INSERT,UPDATE,DELETE ON TABLES TO testagram_app',
      current_user, schema_name
    );
    EXECUTE format(
      'ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I GRANT USAGE,SELECT ON SEQUENCES TO testagram_app',
      current_user, schema_name
    );
  END LOOP;
END;
$grants$;

DO $policies$
DECLARE item RECORD;
policy_name TEXT;
BEGIN
  FOR item IN
    SELECT n.nspname AS schema_name, c.relname AS table_name
    FROM pg_class c
    JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE c.relkind IN ('r','p') AND c.relrowsecurity
      AND n.nspname NOT IN ('pg_catalog','information_schema')
      AND n.nspname NOT LIKE 'pg_toast%'
      AND n.nspname NOT LIKE 'pg_temp_%'
  LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname=item.schema_name AND tablename=item.table_name
        AND roles @> ARRAY['testagram_app']::name[]
    ) THEN
      policy_name := 'testagram_app_backend_access';
      IF EXISTS (
        SELECT 1 FROM pg_policies
        WHERE schemaname=item.schema_name AND tablename=item.table_name
          AND policyname=policy_name
      ) THEN
        policy_name := 'testagram_app_backend_access_v2';
      END IF;
      EXECUTE format(
        'CREATE POLICY %I ON %I.%I TO testagram_app USING (true) WITH CHECK (true)',
        policy_name, item.schema_name, item.table_name
      );
      EXECUTE format(
        'COMMENT ON POLICY %I ON %I.%I IS %L',
        policy_name, item.schema_name, item.table_name,
        'Trusted Backend runtime role only. Per-user authorization is enforced by canonical Backend handlers.'
      );
    END IF;
  END LOOP;
END;
$policies$;

 AS app_password_valid \\gset
\\if :app_password_valid
\\else
\\echo 'TESTAGRAM_APP_PASSWORD must be at least 32 hexadecimal characters (generate with openssl rand -hex 32)'
\\quit 1
\\endif
SELECT format(
  'CREATE ROLE testagram_app WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD %L',
  :'app_password'
)
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') \gexec;

SELECT format(
  'ALTER ROLE testagram_app WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD %L',
  :'app_password'
) \gexec;

DO $role_safety$
DECLARE app_role OID;
BEGIN
  SELECT oid INTO app_role FROM pg_roles WHERE rolname='testagram_app';
  IF app_role IS NULL THEN
    RAISE EXCEPTION 'testagram_app role provisioning failed';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_auth_members WHERE member=app_role) THEN
    RAISE EXCEPTION 'testagram_app must not inherit privileges from any other role';
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_class
    WHERE relowner=app_role AND relkind IN ('r','p','v','m','S','f')
  ) THEN
    RAISE EXCEPTION 'testagram_app must not own database objects';
  END IF;
END;
$role_safety$;

SELECT format('GRANT CONNECT ON DATABASE %I TO testagram_app', current_database()) \gexec;

DO $grants$
DECLARE schema_name TEXT;
BEGIN
  FOR schema_name IN
    SELECT nspname FROM pg_namespace
    WHERE nspname NOT IN ('pg_catalog','information_schema')
      AND nspname NOT LIKE 'pg_toast%'
      AND nspname NOT LIKE 'pg_temp_%'
  LOOP
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO testagram_app', schema_name);
    EXECUTE format('GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA %I TO testagram_app', schema_name);
    EXECUTE format('GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA %I TO testagram_app', schema_name);
    EXECUTE format(
      'ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I GRANT SELECT,INSERT,UPDATE,DELETE ON TABLES TO testagram_app',
      current_user, schema_name
    );
    EXECUTE format(
      'ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA %I GRANT USAGE,SELECT ON SEQUENCES TO testagram_app',
      current_user, schema_name
    );
  END LOOP;
END;
$grants$;

DO $policies$
DECLARE item RECORD;
policy_name TEXT;
BEGIN
  FOR item IN
    SELECT n.nspname AS schema_name, c.relname AS table_name
    FROM pg_class c
    JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE c.relkind IN ('r','p') AND c.relrowsecurity
      AND n.nspname NOT IN ('pg_catalog','information_schema')
      AND n.nspname NOT LIKE 'pg_toast%'
      AND n.nspname NOT LIKE 'pg_temp_%'
  LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname=item.schema_name AND tablename=item.table_name
        AND roles @> ARRAY['testagram_app']::name[]
    ) THEN
      policy_name := 'testagram_app_backend_access';
      IF EXISTS (
        SELECT 1 FROM pg_policies
        WHERE schemaname=item.schema_name AND tablename=item.table_name
          AND policyname=policy_name
      ) THEN
        policy_name := 'testagram_app_backend_access_v2';
      END IF;
      EXECUTE format(
        'CREATE POLICY %I ON %I.%I TO testagram_app USING (true) WITH CHECK (true)',
        policy_name, item.schema_name, item.table_name
      );
      EXECUTE format(
        'COMMENT ON POLICY %I ON %I.%I IS %L',
        policy_name, item.schema_name, item.table_name,
        'Trusted Backend runtime role only. Per-user authorization is enforced by canonical Backend handlers.'
      );
    END IF;
  END LOOP;
END;
$policies$;

