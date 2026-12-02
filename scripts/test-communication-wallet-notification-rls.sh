#!/usr/bin/env bash
set -Eeuo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $roles$
BEGIN
  IF NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN CREATE ROLE service_role NOLOGIN NOBYPASSRLS; END IF;
  IF NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN CREATE ROLE testagram_app NOLOGIN NOBYPASSRLS; END IF;
  IF NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='anon') THEN CREATE ROLE anon NOLOGIN; END IF;
  IF NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN CREATE ROLE authenticated NOLOGIN; END IF;
END;
$roles$;
DO $role_safety$
BEGIN
  IF (SELECT rolbypassrls FROM pg_roles WHERE rolname='service_role')
     OR (SELECT rolbypassrls FROM pg_roles WHERE rolname='testagram_app') THEN
    RAISE EXCEPTION 'Integration roles must be NOBYPASSRLS';
  END IF;
END;
$role_safety$;
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
DO $tables$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    EXECUTE format('CREATE TABLE testagram_local.%I(id integer PRIMARY KEY)',t);
    EXECUTE format('ALTER TABLE testagram_local.%I ENABLE ROW LEVEL SECURITY',t);
    EXECUTE format('INSERT INTO testagram_local.%I VALUES(1)',t);
  END LOOP;
END;
$tables$;
GRANT USAGE ON SCHEMA testagram_local TO service_role,testagram_app,anon,authenticated;
GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA testagram_local TO service_role,testagram_app;
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_communication_wallet_notification_rls.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_communication_wallet_notification_rls.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
SET ROLE service_role;
DO $service_access$
DECLARE t TEXT; n BIGINT;
BEGIN
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    EXECUTE format('SELECT count(*) FROM testagram_local.%I',t) INTO n;
    IF n<>1 THEN RAISE EXCEPTION 'service_role cannot access %',t; END IF;
  END LOOP;
END;
$service_access$;
RESET ROLE;
SET ROLE testagram_app;
DO $app_access$
DECLARE t TEXT; n BIGINT;
BEGIN
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    EXECUTE format('SELECT count(*) FROM testagram_local.%I',t) INTO n;
    IF n<>1 THEN RAISE EXCEPTION 'testagram_app cannot access %',t; END IF;
  END LOOP;
END;
$app_access$;
RESET ROLE;
DO $denials$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    IF has_table_privilege('anon','testagram_local.'||t,'SELECT')
       OR has_table_privilege('authenticated','testagram_local.'||t,'SELECT') THEN
      RAISE EXCEPTION 'client database role has unexpected SELECT on %',t;
    END IF;
    IF NOT EXISTS(SELECT 1 FROM pg_policies WHERE schemaname='testagram_local' AND tablename=t
      AND policyname=t||'_backend_service_access' AND roles @> ARRAY['service_role']::name[]) THEN
      RAISE EXCEPTION 'missing service_role policy on %',t;
    END IF;
    IF NOT EXISTS(SELECT 1 FROM pg_policies WHERE schemaname='testagram_local' AND tablename=t
      AND policyname=t||'_backend_app_access' AND roles @> ARRAY['testagram_app']::name[]) THEN
      RAISE EXCEPTION 'missing testagram_app policy on %',t;
    END IF;
  END LOOP;
END;
$denials$;
SQL
echo "PASS: Backend-only RLS verified for all 23 communication, wallet and notification tables."
