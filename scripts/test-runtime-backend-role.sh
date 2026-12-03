#!/usr/bin/env bash
set -Eeuo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"
export TESTAGRAM_APP_PASSWORD=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $roles$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN CREATE ROLE anon NOLOGIN; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN CREATE ROLE authenticated NOLOGIN; END IF;
END;
$roles$;
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
CREATE TABLE testagram_local.role_probe(id integer PRIMARY KEY);
ALTER TABLE testagram_local.role_probe ENABLE ROW LEVEL SECURITY;
INSERT INTO testagram_local.role_probe VALUES (1);
CREATE TABLE testagram_local.social_moderation_actions (
  id uuid PRIMARY KEY, report_id uuid, target_type text NOT NULL, target_id uuid NOT NULL,
  action text NOT NULL, reason text NOT NULL DEFAULT '', reviewer_user_id uuid NOT NULL,
  expires_at timestamptz, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE testagram_local.social_reports (
  id uuid PRIMARY KEY, reporter_id uuid NOT NULL, target_type text NOT NULL,
  target_id uuid NOT NULL, reason_code text NOT NULL, details text NOT NULL,
  status text NOT NULL, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL
);
CREATE TABLE testagram_local.social_moderation_appeals (
  id uuid PRIMARY KEY, action_id uuid NOT NULL, appellant_id uuid NOT NULL,
  reason text NOT NULL, status text NOT NULL, decided_by uuid,
  decision_reason text NOT NULL DEFAULT '', created_at timestamptz NOT NULL DEFAULT now(),
  decided_at timestamptz
);
CREATE TABLE testagram_local.social_safety_events (
  id uuid PRIMARY KEY, report_id uuid, moderation_action_id uuid, appeal_id uuid,
  actor_kind text NOT NULL, actor_id uuid NOT NULL, event_type text NOT NULL,
  payload jsonb NOT NULL DEFAULT '{}'::jsonb, request_id text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
GRANT USAGE ON SCHEMA testagram_local TO anon,authenticated;
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_moderation_visibility_guard.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_moderation_audit_immutability.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_runtime_backend_role.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_runtime_backend_role.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $role_assertions$
DECLARE app_role OID;
BEGIN
  SELECT oid INTO app_role FROM pg_roles WHERE rolname='testagram_app';
  IF app_role IS NULL THEN RAISE EXCEPTION 'testagram_app was not created'; END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE oid=app_role AND (rolsuper OR rolbypassrls OR rolcreatedb OR rolcreaterole OR rolinherit OR NOT rolcanlogin)) THEN
    RAISE EXCEPTION 'testagram_app is not a least-privilege login role';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_auth_members WHERE member=app_role) THEN
    RAISE EXCEPTION 'testagram_app unexpectedly inherits another role';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_class WHERE relowner=app_role AND relkind IN ('r','p','v','m','S','f')) THEN
    RAISE EXCEPTION 'testagram_app unexpectedly owns database objects';
  END IF;
  IF NOT has_table_privilege('testagram_app','testagram_local.role_probe','SELECT') THEN
    RAISE EXCEPTION 'testagram_app lacks table privileges';
  END IF;
  IF has_table_privilege('anon','testagram_local.role_probe','SELECT')
     OR has_table_privilege('authenticated','testagram_local.role_probe','SELECT') THEN
    RAISE EXCEPTION 'anonymous/authenticated role received direct table access';
  END IF;
  IF NOT EXISTS (
    SELECT 1 FROM pg_policies
    WHERE schemaname='testagram_local' AND tablename='role_probe'
      AND roles @> ARRAY['testagram_app']::name[]
  ) THEN RAISE EXCEPTION 'testagram_app RLS policy was not provisioned'; END IF;
END;
$role_assertions$;

SET ROLE testagram_app;
DO $app_access$
DECLARE n BIGINT;
BEGIN
  SELECT count(*) INTO n FROM testagram_local.role_probe;
  IF n<>1 THEN RAISE EXCEPTION 'NOBYPASSRLS Backend role cannot read its policy-protected table'; END IF;
END;
$app_access$;
RESET ROLE;

CREATE TABLE testagram_local.future_table(id integer PRIMARY KEY);
INSERT INTO testagram_local.future_table VALUES(7);
DO $default_grants$
BEGIN
  IF NOT has_table_privilege('testagram_app','testagram_local.future_table','SELECT') THEN
    RAISE EXCEPTION 'default table privileges were not granted to testagram_app';
  END IF;
END;
$default_grants$;
SQL

echo "PASS: runtime role is NOSUPERUSER/NOBYPASSRLS, owns no objects, receives RLS policies and future-table grants, and client roles remain denied."
