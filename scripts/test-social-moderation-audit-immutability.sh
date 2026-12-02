#!/usr/bin/env bash
set -euo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"
command -v psql >/dev/null

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $roles$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN CREATE ROLE testagram_app NOLOGIN NOBYPASSRLS; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN CREATE ROLE service_role NOLOGIN NOBYPASSRLS; END IF;
END
$roles$;
CREATE SCHEMA IF NOT EXISTS testagram_local;
DROP TABLE IF EXISTS testagram_local.social_moderation_appeals CASCADE;
DROP TABLE IF EXISTS testagram_local.social_safety_events CASCADE;
DROP TABLE IF EXISTS testagram_local.social_moderation_actions CASCADE;
DROP TABLE IF EXISTS testagram_local.social_reports CASCADE;
CREATE TABLE testagram_local.social_reports (
  id uuid PRIMARY KEY, reporter_id uuid NOT NULL, target_type text NOT NULL,
  target_id uuid NOT NULL, reason_code text NOT NULL, details text NOT NULL,
  status text NOT NULL, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL
);
CREATE TABLE testagram_local.social_moderation_actions (
  id uuid PRIMARY KEY, report_id uuid, target_type text NOT NULL, target_id uuid NOT NULL,
  action text NOT NULL, reason text NOT NULL, reviewer_user_id uuid NOT NULL,
  expires_at timestamptz, created_at timestamptz NOT NULL DEFAULT now()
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
GRANT USAGE ON SCHEMA testagram_local TO testagram_app,service_role;
GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA testagram_local TO testagram_app,service_role;
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_moderation_audit_immutability.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_social_moderation_audit_immutability.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO testagram_local.social_reports(id,reporter_id,target_type,target_id,reason_code,details,status,created_at,updated_at)
VALUES('00000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','post','20000000-0000-4000-8000-000000000001','spam','original report details','triaged',now(),now());
INSERT INTO testagram_local.social_moderation_actions(id,report_id,target_type,target_id,action,reason,reviewer_user_id)
VALUES('30000000-0000-4000-8000-000000000001','00000000-0000-4000-8000-000000000001','post','20000000-0000-4000-8000-000000000001','remove_content','policy violation confirmed','40000000-0000-4000-8000-000000000001');
INSERT INTO testagram_local.social_moderation_appeals(id,action_id,appellant_id,reason,status)
VALUES('50000000-0000-4000-8000-000000000001','30000000-0000-4000-8000-000000000001','60000000-0000-4000-8000-000000000001','I believe this action was mistaken','pending');
INSERT INTO testagram_local.social_safety_events(id,moderation_action_id,actor_kind,actor_id,event_type)
VALUES('70000000-0000-4000-8000-000000000001','30000000-0000-4000-8000-000000000001','staff','40000000-0000-4000-8000-000000000001','moderation_action_applied');

DO $immutability$
DECLARE blocked boolean;
BEGIN
  blocked:=false;
  BEGIN UPDATE testagram_local.social_moderation_actions SET reason='rewritten moderation history' WHERE id='30000000-0000-4000-8000-000000000001';
  EXCEPTION WHEN SQLSTATE '55000' THEN blocked:=true; END;
  IF NOT blocked THEN RAISE EXCEPTION 'moderation actions must reject UPDATE'; END IF;

  blocked:=false;
  BEGIN DELETE FROM testagram_local.social_moderation_actions WHERE id='30000000-0000-4000-8000-000000000001';
  EXCEPTION WHEN SQLSTATE '55000' THEN blocked:=true; END;
  IF NOT blocked THEN RAISE EXCEPTION 'moderation actions must reject DELETE'; END IF;

  blocked:=false;
  BEGIN UPDATE testagram_local.social_safety_events SET payload='{"changed":true}' WHERE id='70000000-0000-4000-8000-000000000001';
  EXCEPTION WHEN SQLSTATE '55000' THEN blocked:=true; END;
  IF NOT blocked THEN RAISE EXCEPTION 'safety events must reject UPDATE'; END IF;

  blocked:=false;
  BEGIN DELETE FROM testagram_local.social_reports WHERE id='00000000-0000-4000-8000-000000000001';
  EXCEPTION WHEN SQLSTATE '55000' THEN blocked:=true; END;
  IF NOT blocked THEN RAISE EXCEPTION 'reports must reject DELETE'; END IF;

  blocked:=false;
  BEGIN UPDATE testagram_local.social_reports SET details='rewritten evidence' WHERE id='00000000-0000-4000-8000-000000000001';
  EXCEPTION WHEN SQLSTATE '55000' THEN blocked:=true; END;
  IF NOT blocked THEN RAISE EXCEPTION 'report evidence must reject UPDATE'; END IF;

  UPDATE testagram_local.social_reports SET status='appealed',updated_at=now() WHERE id='00000000-0000-4000-8000-000000000001';
  UPDATE testagram_local.social_moderation_appeals
    SET status='reversed',decided_by='80000000-0000-4000-8000-000000000001',
        decision_reason='Independent reviewer reversed the action',decided_at=now()
    WHERE id='50000000-0000-4000-8000-000000000001';

  blocked:=false;
  BEGIN UPDATE testagram_local.social_moderation_appeals SET decision_reason='changed later' WHERE id='50000000-0000-4000-8000-000000000001';
  EXCEPTION WHEN SQLSTATE '55000' THEN blocked:=true; END;
  IF NOT blocked THEN RAISE EXCEPTION 'decided appeal must reject a second decision'; END IF;
END
$immutability$;

DO $privileges$
BEGIN
  IF has_table_privilege('testagram_app','testagram_local.social_moderation_actions','UPDATE')
     OR has_table_privilege('testagram_app','testagram_local.social_moderation_actions','DELETE')
     OR has_table_privilege('testagram_app','testagram_local.social_safety_events','UPDATE')
     OR has_table_privilege('testagram_app','testagram_local.social_safety_events','DELETE')
     OR has_table_privilege('testagram_app','testagram_local.social_reports','DELETE')
     OR has_table_privilege('testagram_app','testagram_local.social_moderation_appeals','DELETE') THEN
    RAISE EXCEPTION 'Backend runtime role retains mutation privileges on moderation audit evidence';
  END IF;
END
$privileges$;

SELECT 'PASS: moderation actions, safety events, report evidence and single-decision appeals are append-only' AS result;
SQL
