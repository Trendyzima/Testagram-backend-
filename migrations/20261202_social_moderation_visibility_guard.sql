BEGIN;

DO $preflight$
BEGIN
  IF to_regclass('testagram_local.social_moderation_actions') IS NULL THEN
    RAISE EXCEPTION 'social_moderation_actions must exist before moderation visibility guards are installed';
  END IF;
END;
$preflight$;

CREATE OR REPLACE FUNCTION testagram_local.social_moderation_action_active(
  p_target_type TEXT,
  p_target_id UUID,
  p_action TEXT
) RETURNS BOOLEAN
LANGUAGE SQL
STABLE
SET search_path = pg_catalog, testagram_local
AS $function$
  SELECT EXISTS (
    SELECT 1
    FROM testagram_local.social_moderation_actions action
    WHERE action.target_type = p_target_type
      AND action.target_id = p_target_id
      AND action.action = p_action
      AND (action.expires_at IS NULL OR action.expires_at > now())
      AND NOT EXISTS (
        SELECT 1
        FROM testagram_local.social_moderation_actions restoration
        WHERE restoration.target_type = action.target_type
          AND restoration.target_id = action.target_id
          AND restoration.action = 'restore_content'
          AND restoration.created_at > action.created_at
      )
  );
$function$;

REVOKE ALL ON FUNCTION testagram_local.social_moderation_action_active(TEXT,UUID,TEXT) FROM PUBLIC;
DO $grant$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT EXECUTE ON FUNCTION testagram_local.social_moderation_action_active(TEXT,UUID,TEXT) TO testagram_app;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    GRANT EXECUTE ON FUNCTION testagram_local.social_moderation_action_active(TEXT,UUID,TEXT) TO service_role;
  END IF;
END;
$grant$;

COMMIT;
