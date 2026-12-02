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
  IF (SELECT rolbypassrls FROM pg_roles WHERE rolname='service_role') OR (SELECT rolbypassrls FROM pg_roles WHERE rolname='testagram_app') THEN
    RAISE EXCEPTION 'Integration fixture roles must be NOBYPASSRLS to prove policy enforcement';
  END IF;
END;
$role_safety$;
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
CREATE TABLE testagram_local.polls(id integer PRIMARY KEY);
CREATE TABLE testagram_local.poll_options(id integer PRIMARY KEY);
CREATE TABLE testagram_local.poll_votes(id integer PRIMARY KEY);
CREATE TABLE testagram_local.thread_reposts(id integer PRIMARY KEY);
CREATE TABLE testagram_local.thread_likes(id integer PRIMARY KEY);
CREATE TABLE testagram_local.thread_bookmarks(id integer PRIMARY KEY);
ALTER TABLE testagram_local.polls ENABLE ROW LEVEL SECURITY;
ALTER TABLE testagram_local.poll_options ENABLE ROW LEVEL SECURITY;
ALTER TABLE testagram_local.poll_votes ENABLE ROW LEVEL SECURITY;
ALTER TABLE testagram_local.thread_reposts ENABLE ROW LEVEL SECURITY;
ALTER TABLE testagram_local.thread_likes ENABLE ROW LEVEL SECURITY;
ALTER TABLE testagram_local.thread_bookmarks ENABLE ROW LEVEL SECURITY;
GRANT USAGE ON SCHEMA testagram_local TO service_role,testagram_app,anon,authenticated;
GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA testagram_local TO service_role;
INSERT INTO testagram_local.polls VALUES (1);
INSERT INTO testagram_local.poll_options VALUES (1);
INSERT INTO testagram_local.poll_votes VALUES (1);
INSERT INTO testagram_local.thread_reposts VALUES (1);
INSERT INTO testagram_local.thread_likes VALUES (1);
INSERT INTO testagram_local.thread_bookmarks VALUES (1);
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_client_backend_rls_policies.sql
# Replay proves the migration is safe for an interrupted/retried rollout.
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_client_backend_rls_policies.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
SET ROLE service_role;
DO $backend_access$
DECLARE
  relation_name TEXT;
  n BIGINT;
BEGIN
  FOREACH relation_name IN ARRAY ARRAY[
    'testagram_local.polls','testagram_local.poll_options','testagram_local.poll_votes',
    'testagram_local.thread_reposts','testagram_local.thread_likes','testagram_local.thread_bookmarks'
  ] LOOP
    EXECUTE format('SELECT count(*) FROM %s',relation_name) INTO n;
    IF n <> 1 THEN RAISE EXCEPTION 'service_role cannot read seeded row from %', relation_name; END IF;
  END LOOP;
END;
$backend_access$;
RESET ROLE;
SET ROLE testagram_app;
DO $app_access$
DECLARE relation_name TEXT; n BIGINT;
BEGIN
  FOREACH relation_name IN ARRAY ARRAY[
    'testagram_local.polls','testagram_local.poll_options','testagram_local.poll_votes',
    'testagram_local.thread_reposts','testagram_local.thread_likes','testagram_local.thread_bookmarks'
  ] LOOP
    EXECUTE format('SELECT count(*) FROM %s',relation_name) INTO n;
    IF n<>1 THEN RAISE EXCEPTION 'testagram_app cannot read seeded row from %',relation_name; END IF;
  END LOOP;
END;
$app_access$;
RESET ROLE;
DO $client_denial$
DECLARE
  relation_name TEXT;
BEGIN
  FOREACH relation_name IN ARRAY ARRAY[
    'testagram_local.polls','testagram_local.poll_options','testagram_local.poll_votes',
    'testagram_local.thread_reposts','testagram_local.thread_likes','testagram_local.thread_bookmarks'
  ] LOOP
    IF has_table_privilege('anon',relation_name,'SELECT')
       OR has_table_privilege('authenticated',relation_name,'SELECT') THEN
      RAISE EXCEPTION 'client database role unexpectedly has SELECT on %', relation_name;
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname='testagram_local'
        AND tablename=split_part(relation_name,'.',2)
        AND roles @> ARRAY['service_role']::name[]
    ) THEN
      RAISE EXCEPTION 'missing service_role RLS policy on %', relation_name;
    END IF;
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname='testagram_local'
        AND tablename=split_part(relation_name,'.',2)
        AND roles @> ARRAY['testagram_app']::name[]
    ) THEN
      RAISE EXCEPTION 'missing testagram_app RLS policy on %', relation_name;
    END IF;
  END LOOP;
END;
$client_denial$;
SQL
echo "PASS: service_role and testagram_app can access all six RLS-protected relations without BYPASSRLS; anon/authenticated have no SELECT grants."
