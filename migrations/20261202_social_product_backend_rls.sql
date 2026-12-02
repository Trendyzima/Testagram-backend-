-- Explicit Backend-only RLS for the social product and trust/safety data plane.
-- The Backend performs per-user authorization; neither Flutter nor other organs
-- receive direct table access. Preserve existing table grants for trusted roles.
BEGIN;

DO $preflight$
DECLARE
  table_name TEXT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    IF to_regclass('testagram_local.' || table_name) IS NULL THEN
      RAISE EXCEPTION 'Required relation testagram_local.% is missing; apply its owning migration first', table_name;
    END IF;
  END LOOP;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    RAISE EXCEPTION 'service_role is required for Backend-mediated social product access';
  END IF;
END;
$preflight$;

DO $policies$
DECLARE
  table_name TEXT;
  service_policy TEXT;
  app_policy TEXT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    EXECUTE format('ALTER TABLE testagram_local.%I ENABLE ROW LEVEL SECURITY', table_name);
    service_policy := table_name || '_backend_service_access';
    IF NOT EXISTS (
      SELECT 1 FROM pg_policies
      WHERE schemaname='testagram_local' AND tablename=table_name AND policyname=service_policy
    ) THEN
      EXECUTE format(
        'CREATE POLICY %I ON testagram_local.%I TO service_role USING (true) WITH CHECK (true)',
        service_policy, table_name
      );
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
      app_policy := table_name || '_backend_app_access';
      IF NOT EXISTS (
        SELECT 1 FROM pg_policies
        WHERE schemaname='testagram_local' AND tablename=table_name AND policyname=app_policy
      ) THEN
        EXECUTE format(
          'CREATE POLICY %I ON testagram_local.%I TO testagram_app USING (true) WITH CHECK (true)',
          app_policy, table_name
        );
      END IF;
    END IF;
  END LOOP;
END;
$policies$;

REVOKE ALL ON
  testagram_local.social_lists,
  testagram_local.social_list_members,
  testagram_local.social_list_posts,
  testagram_local.post_drafts,
  testagram_local.scheduled_posts,
  testagram_local.stories,
  testagram_local.story_views,
  testagram_local.story_reactions,
  testagram_local.social_reports,
  testagram_local.social_moderation_actions,
  testagram_local.social_moderation_appeals,
  testagram_local.social_safety_events
FROM PUBLIC;

DO $client_revokes$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN
    REVOKE ALL ON
      testagram_local.social_lists,testagram_local.social_list_members,testagram_local.social_list_posts,
      testagram_local.post_drafts,testagram_local.scheduled_posts,testagram_local.stories,
      testagram_local.story_views,testagram_local.story_reactions,testagram_local.social_reports,
      testagram_local.social_moderation_actions,testagram_local.social_moderation_appeals,
      testagram_local.social_safety_events FROM anon;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN
    REVOKE ALL ON
      testagram_local.social_lists,testagram_local.social_list_members,testagram_local.social_list_posts,
      testagram_local.post_drafts,testagram_local.scheduled_posts,testagram_local.stories,
      testagram_local.story_views,testagram_local.story_reactions,testagram_local.social_reports,
      testagram_local.social_moderation_actions,testagram_local.social_moderation_appeals,
      testagram_local.social_safety_events FROM authenticated;
  END IF;
END;
$client_revokes$;

GRANT USAGE ON SCHEMA testagram_local TO service_role;
DO $app_schema$
DECLARE table_name TEXT;
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT USAGE ON SCHEMA testagram_local TO testagram_app;
    FOREACH table_name IN ARRAY ARRAY[
      'social_lists','social_list_members','social_list_posts','post_drafts',
      'scheduled_posts','stories','story_views','story_reactions','social_reports',
      'social_moderation_actions','social_moderation_appeals','social_safety_events'
    ] LOOP
      EXECUTE format('GRANT SELECT,INSERT,UPDATE,DELETE ON testagram_local.%I TO testagram_app',table_name);
    END LOOP;
  END IF;
END;
$app_schema$;

DO $comments$
DECLARE
  table_name TEXT;
BEGIN
  FOREACH table_name IN ARRAY ARRAY[
    'social_lists','social_list_members','social_list_posts','post_drafts',
    'scheduled_posts','stories','story_views','story_reactions','social_reports',
    'social_moderation_actions','social_moderation_appeals','social_safety_events'
  ] LOOP
    EXECUTE format(
      'COMMENT ON POLICY %I ON testagram_local.%I IS %L',
      table_name || '_backend_service_access', table_name,
      'Trusted Backend service_role only; per-user authorization is enforced by canonical Backend handlers.'
    );
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
      EXECUTE format(
        'COMMENT ON POLICY %I ON testagram_local.%I IS %L',
        table_name || '_backend_app_access', table_name,
        'Trusted Testagram Backend application role only; per-user authorization is enforced before SQL access.'
      );
    END IF;
  END LOOP;
END;
$comments$;

COMMIT;
