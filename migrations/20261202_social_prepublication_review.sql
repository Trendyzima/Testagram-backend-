-- Durable, private pre-publication review. Submitted content is not a post and
-- cannot enter feeds, notifications, search, federation, or media delivery
-- until an authorized native staff reviewer approves it.
BEGIN;

CREATE TABLE IF NOT EXISTS testagram_local.social_prepublication_reviews (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  author_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE RESTRICT,
  key_hash TEXT NOT NULL CHECK (key_hash ~ '^[a-f0-9]{64}$'),
  request_hash TEXT NOT NULL CHECK (request_hash ~ '^[a-f0-9]{64}$'),
  content TEXT NOT NULL CHECK (length(content) BETWEEN 1 AND 5000),
  requested_visibility TEXT NOT NULL CHECK (requested_visibility IN ('public','followers','private')),
  moderation JSONB NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(moderation)='object' AND octet_length(moderation::text)<=8192),
  status TEXT NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending','approved','rejected','cancelled')),
  reviewer_user_id UUID REFERENCES testagram_auth.staff_principals(user_id) ON DELETE RESTRICT,
  decision_reason TEXT NOT NULL DEFAULT '' CHECK (length(decision_reason)<=2000),
  published_post_id UUID UNIQUE REFERENCES testagram_local.posts(id) ON DELETE RESTRICT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  decided_at TIMESTAMPTZ,
  UNIQUE(author_id,key_hash),
  CHECK ((status='approved' AND published_post_id IS NOT NULL AND reviewer_user_id IS NOT NULL)
      OR (status<>'approved' AND published_post_id IS NULL))
);

CREATE TABLE IF NOT EXISTS testagram_local.social_prepublication_events (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES testagram_local.social_prepublication_reviews(id) ON DELETE RESTRICT,
  actor_kind TEXT NOT NULL CHECK (actor_kind IN ('author','staff','system')),
  actor_id UUID NOT NULL,
  event_type TEXT NOT NULL CHECK (event_type IN ('submitted','approved','rejected')),
  payload JSONB NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(payload)='object' AND octet_length(payload::text)<=4096),
  request_id TEXT NOT NULL DEFAULT '' CHECK (length(request_id)<=128),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS testagram_local_prepublication_events_idx
  ON testagram_local.social_prepublication_events(review_id,created_at,id);

-- Privilege revocation is the primary control; database triggers add a second
-- line of defence against accidental or over-broad runtime grants.
CREATE OR REPLACE FUNCTION testagram_local.reject_social_prepublication_event_mutation()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $function$
BEGIN
  RAISE EXCEPTION 'social pre-publication audit events are immutable'
    USING ERRCODE = '55000';
END;
$function$;
REVOKE ALL ON FUNCTION testagram_local.reject_social_prepublication_event_mutation() FROM PUBLIC;

DROP TRIGGER IF EXISTS social_prepublication_events_no_row_mutation
  ON testagram_local.social_prepublication_events;
CREATE TRIGGER social_prepublication_events_no_row_mutation
  BEFORE UPDATE OR DELETE ON testagram_local.social_prepublication_events
  FOR EACH ROW EXECUTE FUNCTION testagram_local.reject_social_prepublication_event_mutation();

DROP TRIGGER IF EXISTS social_prepublication_events_no_truncate
  ON testagram_local.social_prepublication_events;
CREATE TRIGGER social_prepublication_events_no_truncate
  BEFORE TRUNCATE ON testagram_local.social_prepublication_events
  FOR EACH STATEMENT EXECUTE FUNCTION testagram_local.reject_social_prepublication_event_mutation();

CREATE INDEX IF NOT EXISTS testagram_local_prepublication_queue_idx
  ON testagram_local.social_prepublication_reviews(created_at,id)
  WHERE status='pending';
CREATE INDEX IF NOT EXISTS testagram_local_prepublication_author_idx
  ON testagram_local.social_prepublication_reviews(author_id,created_at DESC,id DESC);

REVOKE ALL ON testagram_local.social_prepublication_reviews, testagram_local.social_prepublication_events FROM PUBLIC;
DO $grants$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT SELECT,INSERT,UPDATE ON testagram_local.social_prepublication_reviews TO testagram_app;
    GRANT SELECT,INSERT ON testagram_local.social_prepublication_events TO testagram_app;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    GRANT SELECT,INSERT,UPDATE ON testagram_local.social_prepublication_reviews TO service_role;
    GRANT SELECT,INSERT ON testagram_local.social_prepublication_events TO service_role;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN
    REVOKE ALL ON testagram_local.social_prepublication_reviews, testagram_local.social_prepublication_events FROM anon;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN
    REVOKE ALL ON testagram_local.social_prepublication_reviews, testagram_local.social_prepublication_events FROM authenticated;
  END IF;
END;
$grants$;

COMMENT ON TABLE testagram_local.social_prepublication_events IS
  'Append-only audit trail for pre-publication submissions and staff decisions; no UPDATE or DELETE grants are issued.';
COMMENT ON TABLE testagram_local.social_prepublication_reviews IS
  'Private pre-publication submissions. Only the author status endpoint and MFA-gated native staff moderation workflow may access records; approval is the only path that creates a visible post.';

COMMIT;
