BEGIN;

DO $preflight$
BEGIN
  IF to_regclass('testagram_local.social_reports') IS NULL
     OR to_regclass('testagram_local.social_moderation_actions') IS NULL
     OR to_regclass('testagram_local.social_moderation_appeals') IS NULL
     OR to_regclass('testagram_local.social_safety_events') IS NULL THEN
    RAISE EXCEPTION 'social safety tables must exist before audit immutability is installed';
  END IF;
END;
$preflight$;

CREATE OR REPLACE FUNCTION testagram_local.reject_social_moderation_audit_mutation()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, testagram_local
AS $function$
BEGIN
  RAISE EXCEPTION 'Testagram moderation audit rows are append-only'
    USING ERRCODE='55000';
END;
$function$;

CREATE OR REPLACE FUNCTION testagram_local.guard_social_report_evidence()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, testagram_local
AS $function$
BEGIN
  IF NEW.reporter_id IS DISTINCT FROM OLD.reporter_id
     OR NEW.target_type IS DISTINCT FROM OLD.target_type
     OR NEW.target_id IS DISTINCT FROM OLD.target_id
     OR NEW.reason_code IS DISTINCT FROM OLD.reason_code
     OR NEW.details IS DISTINCT FROM OLD.details
     OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'Testagram report evidence fields are immutable'
      USING ERRCODE='55000';
  END IF;
  RETURN NEW;
END;
$function$;

CREATE OR REPLACE FUNCTION testagram_local.guard_social_moderation_appeal_decision()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, testagram_local
AS $function$
BEGIN
  IF TG_OP='DELETE' THEN
    RAISE EXCEPTION 'Testagram moderation appeals cannot be deleted'
      USING ERRCODE='55000';
  END IF;
  IF NEW.action_id IS DISTINCT FROM OLD.action_id
     OR NEW.appellant_id IS DISTINCT FROM OLD.appellant_id
     OR NEW.reason IS DISTINCT FROM OLD.reason
     OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'Testagram appeal evidence fields are immutable'
      USING ERRCODE='55000';
  END IF;
  IF OLD.status <> 'pending' OR NEW.status NOT IN ('upheld','reversed','withdrawn') THEN
    RAISE EXCEPTION 'Testagram appeal decision must be a single transition from pending'
      USING ERRCODE='55000';
  END IF;
  IF NEW.decided_by IS NULL OR NEW.decided_at IS NULL OR length(btrim(NEW.decision_reason)) < 8 THEN
    RAISE EXCEPTION 'Testagram appeal decision requires reviewer, timestamp and reason'
      USING ERRCODE='23514';
  END IF;
  RETURN NEW;
END;
$function$;

DROP TRIGGER IF EXISTS social_moderation_actions_append_only ON testagram_local.social_moderation_actions;
CREATE TRIGGER social_moderation_actions_append_only
  BEFORE UPDATE OR DELETE ON testagram_local.social_moderation_actions
  FOR EACH ROW EXECUTE FUNCTION testagram_local.reject_social_moderation_audit_mutation();

DROP TRIGGER IF EXISTS social_safety_events_append_only ON testagram_local.social_safety_events;
CREATE TRIGGER social_safety_events_append_only
  BEFORE UPDATE OR DELETE ON testagram_local.social_safety_events
  FOR EACH ROW EXECUTE FUNCTION testagram_local.reject_social_moderation_audit_mutation();

DROP TRIGGER IF EXISTS social_reports_evidence_immutable ON testagram_local.social_reports;
CREATE TRIGGER social_reports_evidence_immutable
  BEFORE UPDATE ON testagram_local.social_reports
  FOR EACH ROW EXECUTE FUNCTION testagram_local.guard_social_report_evidence();

DROP TRIGGER IF EXISTS social_reports_no_delete ON testagram_local.social_reports;
CREATE TRIGGER social_reports_no_delete
  BEFORE DELETE ON testagram_local.social_reports
  FOR EACH ROW EXECUTE FUNCTION testagram_local.reject_social_moderation_audit_mutation();

DROP TRIGGER IF EXISTS social_moderation_appeals_single_decision ON testagram_local.social_moderation_appeals;
CREATE TRIGGER social_moderation_appeals_single_decision
  BEFORE UPDATE OR DELETE ON testagram_local.social_moderation_appeals
  FOR EACH ROW EXECUTE FUNCTION testagram_local.guard_social_moderation_appeal_decision();

REVOKE UPDATE,DELETE ON testagram_local.social_moderation_actions,testagram_local.social_safety_events FROM PUBLIC;
REVOKE DELETE ON testagram_local.social_reports,testagram_local.social_moderation_appeals FROM PUBLIC;

DO $role_revokes$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    REVOKE UPDATE,DELETE ON testagram_local.social_moderation_actions,testagram_local.social_safety_events FROM testagram_app;
    REVOKE DELETE ON testagram_local.social_reports,testagram_local.social_moderation_appeals FROM testagram_app;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    REVOKE UPDATE,DELETE ON testagram_local.social_moderation_actions,testagram_local.social_safety_events FROM service_role;
    REVOKE DELETE ON testagram_local.social_reports,testagram_local.social_moderation_appeals FROM service_role;
  END IF;
END;
$role_revokes$;

COMMIT;
