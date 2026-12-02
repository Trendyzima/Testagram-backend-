-- Explicit Backend-only RLS for communication, wallet and notification persistence.
-- Per-user and per-conversation authorization remains in canonical Backend handlers.
-- No Flutter/client role receives direct SQL access.
BEGIN;

DO $preflight$
DECLARE t TEXT;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    RAISE EXCEPTION 'service_role is required';
  END IF;
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    IF to_regclass('testagram_local.'||t) IS NULL THEN
      RAISE EXCEPTION 'Required relation testagram_local.% is missing; apply its owning migration first',t;
    END IF;
  END LOOP;
END;
$preflight$;

DO $policies$
DECLARE t TEXT; p TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    EXECUTE format('ALTER TABLE testagram_local.%I ENABLE ROW LEVEL SECURITY',t);
    p:=t||'_backend_service_access';
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname='testagram_local' AND tablename=t AND policyname=p) THEN
      EXECUTE format('CREATE POLICY %I ON testagram_local.%I TO service_role USING (true) WITH CHECK (true)',p,t);
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
      p:=t||'_backend_app_access';
      IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname='testagram_local' AND tablename=t AND policyname=p) THEN
        EXECUTE format('CREATE POLICY %I ON testagram_local.%I TO testagram_app USING (true) WITH CHECK (true)',p,t);
      END IF;
    END IF;
  END LOOP;
END;
$policies$;

REVOKE ALL ON testagram_local.conversations,
  testagram_local.conversation_members,
  testagram_local.messages,
  testagram_local.message_reactions,
  testagram_local.message_stars,
  testagram_local.call_sessions,
  testagram_local.call_participants,
  testagram_local.communication_outbox,
  testagram_local.wallets,
  testagram_local.wallet_transfers,
  testagram_local.wallet_ledger_entries,
  testagram_local.wallet_transactions,
  testagram_local.wallet_topups,
  testagram_local.audio_spaces,
  testagram_local.audio_space_participants,
  testagram_local.audio_space_speaker_requests,
  testagram_local.audio_space_superchats,
  testagram_local.notification_events,
  testagram_local.notification_deliveries,
  testagram_local.push_devices,
  testagram_local.notification_preferences,
  testagram_local.notification_reaction_aggregates,
  testagram_local.notification_push_attempts FROM PUBLIC;

DO $client_roles$
DECLARE t TEXT; rels TEXT;
BEGIN
  rels := 'testagram_local.conversations,testagram_local.conversation_members,testagram_local.messages,testagram_local.message_reactions,testagram_local.message_stars,testagram_local.call_sessions,testagram_local.call_participants,testagram_local.communication_outbox,testagram_local.wallets,testagram_local.wallet_transfers,testagram_local.wallet_ledger_entries,testagram_local.wallet_transactions,testagram_local.wallet_topups,testagram_local.audio_spaces,testagram_local.audio_space_participants,testagram_local.audio_space_speaker_requests,testagram_local.audio_space_superchats,testagram_local.notification_events,testagram_local.notification_deliveries,testagram_local.push_devices,testagram_local.notification_preferences,testagram_local.notification_reaction_aggregates,testagram_local.notification_push_attempts';
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN
    EXECUTE 'REVOKE ALL ON ' || rels || ' FROM anon';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN
    EXECUTE 'REVOKE ALL ON ' || rels || ' FROM authenticated';
  END IF;
END;
$client_roles$;

GRANT USAGE ON SCHEMA testagram_local TO service_role;
DO $schema_grants$
DECLARE t TEXT;
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT USAGE ON SCHEMA testagram_local TO testagram_app;
    FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
      EXECUTE format('GRANT SELECT,INSERT,UPDATE,DELETE ON testagram_local.%I TO testagram_app',t);
    END LOOP;
  END IF;
END;
$schema_grants$;

DO $comments$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts'] LOOP
    EXECUTE format('COMMENT ON POLICY %I ON testagram_local.%I IS %L',
      t||'_backend_service_access',t,
      'Trusted Backend service_role only. End-user authorization is enforced by canonical Backend handlers.');
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
      EXECUTE format('COMMENT ON POLICY %I ON testagram_local.%I IS %L',
        t||'_backend_app_access',t,
        'Trusted Testagram Backend application role only. End-user authorization is enforced before SQL access.');
    END IF;
  END LOOP;
END;
$comments$;

COMMIT;
