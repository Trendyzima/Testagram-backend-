-- Explicit backend-only RLS policies for client-backed poll and thread interactions.
-- Flutter never receives direct PostgreSQL access. The canonical Backend uses
-- service_role after applying identity, visibility, block and moderation checks.
-- This closes reliance on an implicit BYPASSRLS property of service_role.
BEGIN;

DO $preflight$
DECLARE
  relation_name TEXT;
BEGIN
  FOREACH relation_name IN ARRAY ARRAY[
    'testagram_local.polls',
    'testagram_local.poll_options',
    'testagram_local.poll_votes',
    'testagram_local.thread_reposts',
    'testagram_local.thread_likes',
    'testagram_local.thread_bookmarks'
  ] LOOP
    IF to_regclass(relation_name) IS NULL THEN
      RAISE EXCEPTION 'Required client-backed relation % is missing; apply its owning migration first', relation_name;
    END IF;
  END LOOP;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    RAISE EXCEPTION 'service_role is required for Backend-mediated access to poll and thread interaction tables';
  END IF;
END;
$preflight$;

-- Keep the application boundary explicit. These are not end-user policies:
-- service_role is held only by the trusted Backend, never by Flutter/mobile apps.
DO $policies$
DECLARE
  relation_name TEXT;
  policy_name TEXT;
  app_policy_name TEXT;
BEGIN
  FOREACH relation_name IN ARRAY ARRAY[
    'testagram_local.polls',
    'testagram_local.poll_options',
    'testagram_local.poll_votes',
    'testagram_local.thread_reposts',
    'testagram_local.thread_likes',
    'testagram_local.thread_bookmarks'
  ] LOOP
    policy_name := replace(split_part(relation_name, '.', 2), '-', '_') || '_backend_service_access';
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname='testagram_local'
        AND tablename=split_part(relation_name, '.', 2)
        AND policyname=policy_name
    ) THEN
      EXECUTE format(
        'CREATE POLICY %I ON %s TO service_role USING (true) WITH CHECK (true)',
        policy_name, relation_name
      );
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
      app_policy_name := replace(split_part(relation_name, '.', 2), '-', '_') || '_backend_app_access';
      IF NOT EXISTS (
        SELECT 1 FROM pg_policies
        WHERE schemaname='testagram_local'
          AND tablename=split_part(relation_name, '.', 2)
          AND policyname=app_policy_name
      ) THEN
        EXECUTE format(
          'CREATE POLICY %I ON %s TO testagram_app USING (true) WITH CHECK (true)',
          app_policy_name, relation_name
        );
      END IF;
    END IF;
  END LOOP;
END;
$policies$;

-- Reassert least privilege at the database boundary. Existing grants are kept
-- compatible with the API handlers; public/anonymous/authenticated roles get none.
REVOKE ALL ON
  testagram_local.polls,
  testagram_local.poll_options,
  testagram_local.poll_votes,
  testagram_local.thread_reposts,
  testagram_local.thread_likes,
  testagram_local.thread_bookmarks
FROM PUBLIC;

DO $client_revokes$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN
    REVOKE ALL ON testagram_local.polls,testagram_local.poll_options,testagram_local.poll_votes,
      testagram_local.thread_reposts,testagram_local.thread_likes,testagram_local.thread_bookmarks FROM anon;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN
    REVOKE ALL ON testagram_local.polls,testagram_local.poll_options,testagram_local.poll_votes,
      testagram_local.thread_reposts,testagram_local.thread_likes,testagram_local.thread_bookmarks FROM authenticated;
  END IF;
END;
$client_revokes$;

GRANT USAGE ON SCHEMA testagram_local TO service_role;
DO $app_grants$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT USAGE ON SCHEMA testagram_local TO testagram_app;
    GRANT SELECT,INSERT,UPDATE,DELETE ON
      testagram_local.polls,testagram_local.poll_options,testagram_local.poll_votes,
      testagram_local.thread_reposts,testagram_local.thread_likes,testagram_local.thread_bookmarks
    TO testagram_app;
  END IF;
END;
$app_grants$;
GRANT SELECT,INSERT,UPDATE,DELETE ON
  testagram_local.polls,testagram_local.poll_options,testagram_local.poll_votes
TO service_role;
GRANT SELECT,INSERT,DELETE ON
  testagram_local.thread_reposts,testagram_local.thread_likes,testagram_local.thread_bookmarks
TO service_role;

COMMENT ON POLICY polls_backend_service_access ON testagram_local.polls IS
  'Trusted Backend service role only; per-user authorization is enforced before SQL access.';
COMMENT ON POLICY poll_options_backend_service_access ON testagram_local.poll_options IS
  'Trusted Backend service role only; never expose poll option storage to client database roles.';
COMMENT ON POLICY poll_votes_backend_service_access ON testagram_local.poll_votes IS
  'Trusted Backend service role only; one-vote and poll-visibility rules are enforced by Backend transactions.';
COMMENT ON POLICY thread_reposts_backend_service_access ON testagram_local.thread_reposts IS
  'Trusted Backend service role only; viewer and target visibility are enforced by Backend.';
COMMENT ON POLICY thread_likes_backend_service_access ON testagram_local.thread_likes IS
  'Trusted Backend service role only; viewer and target visibility are enforced by Backend.';
COMMENT ON POLICY thread_bookmarks_backend_service_access ON testagram_local.thread_bookmarks IS
  'Trusted Backend service role only; bookmarks remain private to their owner through Backend APIs.';

COMMIT;
