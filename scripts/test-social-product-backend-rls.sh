#!/usr/bin/env bash
set -Eeuo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $roles$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN CREATE ROLE service_role NOLOGIN NOBYPASSRLS; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN CREATE ROLE testagram_app NOLOGIN NOBYPASSRLS; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN CREATE ROLE anon NOLOGIN; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN CREATE ROLE authenticated NOLOGIN; END IF;
END;
$roles$;
DO $role_safety$
BEGIN
  IF (SELECT rolbypassrls FROM pg_roles WHERE rolname='service_role')
     OR (SELECT rolbypassrls FROM pg_roles WHERE rolname='testagram_app') THEN
    RAISE EXCEPTION 'Integration roles must be NOBYPASSRLS to prove policy enforcement';
  END IF;
END;
$role_safety$;
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
DO $tables$
DECLARE table_name TEXT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    EXECUTE format('CREATE TABLE testagram_local.%I (id integer PRIMARY KEY)',table_name);
    EXECUTE format('ALTER TABLE testagram_local.%I ENABLE ROW LEVEL SECURITY',table_name);
    EXECUTE format('INSERT INTO testagram_local.%I VALUES (1)',table_name);
  END LOOP;
END;
$tables$;
GRANT USAGE ON SCHEMA testagram_local TO service_role,testagram_app,anon,authenticated;
GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA testagram_local TO service_role,testagram_app;
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_product_backend_rls.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_product_backend_rls.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
SET ROLE service_role;
DO $service_access$
DECLARE table_name TEXT;
n BIGINT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    EXECUTE format('SELECT count(*) FROM testagram_local.%I',table_name) INTO n;
    IF n <> 1 THEN RAISE EXCEPTION 'service_role cannot read seeded row from %',table_name; END IF;
  END LOOP;
END;
$service_access$;
RESET ROLE;
SET ROLE testagram_app;
DO $app_access$
DECLARE table_name TEXT;
n BIGINT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    EXECUTE format('SELECT count(*) FROM testagram_local.%I',table_name) INTO n;
    IF n <> 1 THEN RAISE EXCEPTION 'testagram_app cannot read seeded row from %',table_name; END IF;
  END LOOP;
END;
$app_access$;
RESET ROLE;
DO $client_denial$
DECLARE table_name TEXT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    IF has_table_privilege('anon','testagram_local.'||table_name,'SELECT')
       OR has_table_privilege('authenticated','testagram_local.'||table_name,'SELECT') THEN
      RAISE EXCEPTION 'client database role unexpectedly has SELECT on %',table_name;
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname='testagram_local' AND tablename=table_name
        AND policyname=table_name||'_backend_service_access'
        AND roles @> ARRAY['service_role']::name[]
    ) THEN
      RAISE EXCEPTION 'missing service_role policy on %',table_name;
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname='testagram_local' AND tablename=table_name
        AND policyname=table_name||'_backend_app_access'
        AND roles @> ARRAY['testagram_app']::name[]
    ) THEN
      RAISE EXCEPTION 'missing testagram_app policy on %',table_name;
    END IF;
  END LOOP;
END;
$client_denial$;
SQL
echo "PASS: both trusted Backend roles access all 12 social product/trust tables without BYPASSRLS; anon/authenticated have no SELECT grants."
