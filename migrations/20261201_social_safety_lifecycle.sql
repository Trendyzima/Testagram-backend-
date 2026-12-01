-- Additive trust-and-safety lifecycle support for existing and fresh PostgreSQL volumes.
-- Does not enable automated enforcement or grant staff moderation permissions.
BEGIN;

DO $prerequisites$
BEGIN
  IF to_regclass('testagram_local.social_reports') IS NULL
     OR to_regclass('testagram_local.social_moderation_actions') IS NULL
     OR to_regclass('testagram_local.social_moderation_appeals') IS NULL
     OR to_regclass('testagram_auth.staff_principals') IS NULL THEN
    RAISE EXCEPTION 'Testagram social platform foundation and native staff schema must be applied before trust/safety lifecycle';
  END IF;
END;
$prerequisites$;

ALTER TABLE testagram_local.social_reports
  ADD COLUMN IF NOT EXISTS evidence_refs JSONB NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS severity TEXT NOT NULL DEFAULT 'normal',
  ADD COLUMN IF NOT EXISTS assigned_reviewer_user_id UUID REFERENCES testagram_auth.staff_principals(user_id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS triaged_at TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS closed_at TIMESTAMPTZ;

DO $constraints$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='testagram_local.social_reports'::regclass AND conname='social_reports_evidence_refs_array_check') THEN
    ALTER TABLE testagram_local.social_reports ADD CONSTRAINT social_reports_evidence_refs_array_check
      CHECK (jsonb_typeof(evidence_refs)='array' AND jsonb_array_length(evidence_refs)<=5);
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='testagram_local.social_reports'::regclass AND conname='social_reports_severity_check') THEN
    ALTER TABLE testagram_local.social_reports ADD CONSTRAINT social_reports_severity_check
      CHECK (severity IN ('low','normal','high','urgent'));
  END IF;
END;
$constraints$;

CREATE INDEX IF NOT EXISTS testagram_local_social_reports_severity_queue_idx
  ON testagram_local.social_reports(severity DESC,created_at,id)
  WHERE status IN ('open','triaged','appealed');
CREATE INDEX IF NOT EXISTS testagram_local_social_reports_assignee_idx
  ON testagram_local.social_reports(assigned_reviewer_user_id,status,updated_at DESC)
  WHERE assigned_reviewer_user_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS testagram_local_social_appeals_one_pending_idx
  ON testagram_local.social_moderation_appeals(action_id,appellant_id)
  WHERE status='pending';

CREATE TABLE IF NOT EXISTS testagram_local.social_safety_events (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  report_id UUID REFERENCES testagram_local.social_reports(id) ON DELETE RESTRICT,
  moderation_action_id UUID REFERENCES testagram_local.social_moderation_actions(id) ON DELETE RESTRICT,
  appeal_id UUID REFERENCES testagram_local.social_moderation_appeals(id) ON DELETE RESTRICT,
  actor_kind TEXT NOT NULL CHECK (actor_kind IN ('reporter','staff','system')),
  actor_id UUID NOT NULL,
  event_type TEXT NOT NULL CHECK (event_type IN (
    'report_submitted','report_triaged','report_assigned','moderation_action_applied',
    'appeal_submitted','appeal_decided','appeal_withdrawn','report_closed'
  )),
  payload JSONB NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(payload)='object' AND octet_length(payload::text)<=4096),
  request_id TEXT NOT NULL DEFAULT '' CHECK (length(request_id)<=128),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (report_id IS NOT NULL OR moderation_action_id IS NOT NULL OR appeal_id IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS testagram_local_social_safety_events_report_idx
  ON testagram_local.social_safety_events(report_id,created_at,id)
  WHERE report_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS testagram_local_social_safety_events_appeal_idx
  ON testagram_local.social_safety_events(appeal_id,created_at,id)
  WHERE appeal_id IS NOT NULL;

REVOKE ALL ON
  testagram_local.social_reports,
  testagram_local.social_moderation_actions,
  testagram_local.social_moderation_appeals,
  testagram_local.social_safety_events
FROM PUBLIC;
DO $client_role_revokes$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN
    EXECUTE 'REVOKE ALL ON testagram_local.social_reports,testagram_local.social_moderation_actions,testagram_local.social_moderation_appeals,testagram_local.social_safety_events FROM anon';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN
    EXECUTE 'REVOKE ALL ON testagram_local.social_reports,testagram_local.social_moderation_actions,testagram_local.social_moderation_appeals,testagram_local.social_safety_events FROM authenticated';
  END IF;
END;
$client_role_revokes$;
DO $grants$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT SELECT,INSERT ON testagram_local.social_safety_events TO testagram_app;
    GRANT SELECT,INSERT ON testagram_local.social_reports TO testagram_app;
    GRANT SELECT,INSERT,UPDATE ON testagram_local.social_moderation_appeals TO testagram_app;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    GRANT SELECT,INSERT ON testagram_local.social_safety_events TO service_role;
    GRANT SELECT,INSERT ON testagram_local.social_reports TO service_role;
    GRANT SELECT,INSERT,UPDATE ON testagram_local.social_moderation_appeals TO service_role;
  END IF;
END;
$grants$;

COMMENT ON TABLE testagram_local.social_safety_events IS 'Append-only trust-and-safety lifecycle events; application roles have no UPDATE or DELETE privilege.';
COMMENT ON COLUMN testagram_local.social_reports.evidence_refs IS 'Bounded opaque Testagram object references; never provider URLs or public storage capabilities.';

COMMIT;
