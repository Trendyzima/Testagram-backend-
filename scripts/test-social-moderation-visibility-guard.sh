#!/usr/bin/env bash
set -euo pipefail

: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"
command -v psql >/dev/null

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $roles$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    CREATE ROLE service_role NOLOGIN NOBYPASSRLS;
  END IF;
END
$roles$;
CREATE SCHEMA IF NOT EXISTS testagram_local;
DROP TABLE IF EXISTS testagram_local.social_moderation_actions CASCADE;
CREATE TABLE testagram_local.social_moderation_actions (
  id uuid PRIMARY KEY,
  target_type text NOT NULL,
  target_id uuid NOT NULL,
  action text NOT NULL,
  expires_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
GRANT USAGE ON SCHEMA testagram_local TO service_role;
GRANT SELECT ON testagram_local.social_moderation_actions TO service_role;
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_moderation_visibility_guard.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_moderation_visibility_guard.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO testagram_local.social_moderation_actions(id,target_type,target_id,action,expires_at,created_at) VALUES
 ('00000000-0000-4000-8000-000000000001','post','10000000-0000-4000-8000-000000000001','remove_content',NULL,now()),
 ('00000000-0000-4000-8000-000000000002','account','10000000-0000-4000-8000-000000000002','suspend_account',now()-interval '1 minute',now()-interval '2 minutes'),
 ('00000000-0000-4000-8000-000000000003','story','10000000-0000-4000-8000-000000000003','limit_reach',NULL,now()),
 ('00000000-0000-4000-8000-000000000004','post','10000000-0000-4000-8000-000000000004','remove_content',NULL,now()-interval '2 minutes'),
 ('00000000-0000-4000-8000-000000000005','post','10000000-0000-4000-8000-000000000004','restore_content',NULL,now()-interval '1 minute');

SET ROLE service_role;
DO $assertions$
BEGIN
  IF NOT testagram_local.social_moderation_action_active('post','10000000-0000-4000-8000-000000000001','remove_content') THEN
    RAISE EXCEPTION 'active remove_content action was not enforced';
  END IF;
  IF testagram_local.social_moderation_action_active('account','10000000-0000-4000-8000-000000000002','suspend_account') THEN
    RAISE EXCEPTION 'expired suspension must not remain active';
  END IF;
  IF NOT testagram_local.social_moderation_action_active('story','10000000-0000-4000-8000-000000000003','limit_reach') THEN
    RAISE EXCEPTION 'active reach limit was not enforced';
  END IF;
  IF testagram_local.social_moderation_action_active('post','10000000-0000-4000-8000-000000000004','remove_content') THEN
    RAISE EXCEPTION 'later restore_content action did not reverse the earlier enforcement';
  END IF;
  IF testagram_local.social_moderation_action_active('post','10000000-0000-4000-8000-000000000005','remove_content') THEN
    RAISE EXCEPTION 'moderation action lookup crossed target IDs';
  END IF;
END
$assertions$;
RESET ROLE;

DO $catalog$
DECLARE cfg text[];
BEGIN
  SELECT proconfig INTO cfg FROM pg_proc
  WHERE oid='testagram_local.social_moderation_action_active(text,uuid,text)'::regprocedure;
  IF cfg IS NULL OR NOT EXISTS (SELECT 1 FROM unnest(cfg) v WHERE v LIKE 'search_path=%') THEN
    RAISE EXCEPTION 'moderation visibility function must pin search_path';
  END IF;
  IF (SELECT prosecdef FROM pg_proc WHERE oid='testagram_local.social_moderation_action_active(text,uuid,text)'::regprocedure) THEN
    RAISE EXCEPTION 'moderation visibility function must not be SECURITY DEFINER';
  END IF;
END
$catalog$;

SELECT 'PASS: moderation visibility action, expiry, restoration, isolation and invoker permissions verified' AS result;
SQL
