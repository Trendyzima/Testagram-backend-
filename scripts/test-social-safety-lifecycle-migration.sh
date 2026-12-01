#!/usr/bin/env bash
set -Eeuo pipefail

: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL database}"
command -v psql >/dev/null 2>&1 || { echo "psql is required" >&2; exit 2; }
root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
CREATE SCHEMA testagram_local;
CREATE SCHEMA testagram_auth;
DO $roles$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN CREATE ROLE testagram_app NOLOGIN; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN CREATE ROLE service_role NOLOGIN; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN CREATE ROLE anon NOLOGIN; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN CREATE ROLE authenticated NOLOGIN; END IF;
END;
$roles$;
GRANT USAGE ON SCHEMA testagram_local,testagram_auth TO testagram_app,service_role;
CREATE TABLE testagram_auth.staff_principals(user_id uuid PRIMARY KEY);
CREATE TABLE testagram_local.social_reports(
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  reporter_id uuid NOT NULL,
  target_type text NOT NULL,
  target_id uuid NOT NULL,
  reason_code text NOT NULL,
  details text NOT NULL DEFAULT '',
  status text NOT NULL DEFAULT 'open',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(reporter_id,target_type,target_id)
);
CREATE TABLE testagram_local.social_moderation_actions(
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  target_type text NOT NULL,
  target_id uuid NOT NULL,
  action text NOT NULL,
  expires_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE testagram_local.social_moderation_appeals(
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  action_id uuid NOT NULL REFERENCES testagram_local.social_moderation_actions(id),
  appellant_id uuid NOT NULL,
  reason text NOT NULL,
  status text NOT NULL DEFAULT 'pending',
  decision_reason text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  decided_at timestamptz
);
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f "$root/migrations/20261201_social_safety_lifecycle.sql"
# Replay must be safe; this also checks IF NOT EXISTS and constraint guards.
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f "$root/migrations/20261201_social_safety_lifecycle.sql"

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $checks$
DECLARE
  report_id uuid := gen_random_uuid();
  v_action_uuid uuid := gen_random_uuid();
  appellant uuid := gen_random_uuid();
  first_appeal uuid;
  second_appeal uuid;
  staff_id uuid := gen_random_uuid();
BEGIN
  INSERT INTO testagram_auth.staff_principals(user_id) VALUES(staff_id);
  INSERT INTO testagram_local.social_reports(id,reporter_id,target_type,target_id,reason_code,details,evidence_refs)
  VALUES(report_id,gen_random_uuid(),'post',gen_random_uuid(),'spam','CI safety lifecycle fixture','[]'::jsonb);
  UPDATE testagram_local.social_reports SET assigned_reviewer_user_id=staff_id,severity='urgent',status='triaged',triaged_at=now()
  WHERE id=report_id;
  IF NOT EXISTS (SELECT 1 FROM testagram_local.social_reports WHERE id=report_id AND assigned_reviewer_user_id=staff_id AND severity='urgent') THEN
    RAISE EXCEPTION 'report assignment/severity fields did not persist';
  END IF;
  INSERT INTO testagram_local.social_moderation_actions(id,target_type,target_id,action)
  VALUES(v_action_uuid,'account',appellant,'suspend_account');
  INSERT INTO testagram_local.social_moderation_appeals(action_id,appellant_id,reason)
  VALUES(v_action_uuid,appellant,'CI appeal reason') RETURNING id INTO first_appeal;
  INSERT INTO testagram_local.social_moderation_appeals(action_id,appellant_id,reason)
  VALUES(v_action_uuid,appellant,'duplicate CI appeal')
  ON CONFLICT (action_id,appellant_id) WHERE status='pending' DO NOTHING
  RETURNING id INTO second_appeal;
  IF first_appeal IS NULL OR second_appeal IS NOT NULL THEN
    RAISE EXCEPTION 'pending appeal uniqueness is not enforced';
  END IF;
  INSERT INTO testagram_local.social_safety_events(report_id,actor_kind,actor_id,event_type,payload)
  VALUES(report_id,'staff',staff_id,'report_triaged','{"severity":"urgent"}'::jsonb);
  IF NOT has_table_privilege('testagram_app','testagram_local.social_safety_events','SELECT')
     OR NOT has_table_privilege('testagram_app','testagram_local.social_safety_events','INSERT')
     OR has_table_privilege('testagram_app','testagram_local.social_safety_events','UPDATE')
     OR has_table_privilege('testagram_app','testagram_local.social_safety_events','DELETE') THEN
    RAISE EXCEPTION 'safety event table is not append-only for testagram_app';
  END IF;
  IF NOT has_table_privilege('service_role','testagram_local.social_safety_events','SELECT')
     OR NOT has_table_privilege('service_role','testagram_local.social_safety_events','INSERT')
     OR has_table_privilege('service_role','testagram_local.social_safety_events','UPDATE')
     OR has_table_privilege('service_role','testagram_local.social_safety_events','DELETE') THEN
    RAISE EXCEPTION 'safety event table is not append-only for service_role';
  END IF;
  IF has_table_privilege('anon','testagram_local.social_reports','SELECT')
     OR has_table_privilege('authenticated','testagram_local.social_reports','SELECT')
     OR has_table_privilege('anon','testagram_local.social_safety_events','SELECT')
     OR has_table_privilege('authenticated','testagram_local.social_safety_events','SELECT') THEN
    RAISE EXCEPTION 'client roles must not read private reports or safety audit events';
  END IF;
  BEGIN
    UPDATE testagram_local.social_reports SET evidence_refs='[1,2,3,4,5,6]'::jsonb WHERE id=report_id;
    RAISE EXCEPTION 'oversized evidence reference array unexpectedly succeeded';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
END;
$checks$;
SQL

echo "PASS: trust/safety migration applies, replays, enforces evidence bounds and pending appeal uniqueness, and keeps safety events append-only."
