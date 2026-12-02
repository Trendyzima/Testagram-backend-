#!/usr/bin/env bash
set -Eeuo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
CREATE TABLE testagram_local.stories (
  id UUID PRIMARY KEY,
  author_id UUID NOT NULL,
  media_key TEXT NOT NULL,
  media_type TEXT NOT NULL,
  caption TEXT NOT NULL DEFAULT '',
  visibility TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at TIMESTAMPTZ NOT NULL,
  deleted_at TIMESTAMPTZ
);
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_story_idempotency.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_story_idempotency.sql

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO testagram_local.stories(id,author_id,media_key,media_type,visibility,expires_at,client_story_id)
VALUES('00000000-0000-4000-8000-000000000001','00000000-0000-4000-8000-000000000011',
       'users/owner/0123456789abcdef0123456789abcdef','image','followers',now()+interval '24 hours','client-story-0001');

INSERT INTO testagram_local.stories(id,author_id,media_key,media_type,visibility,expires_at,client_story_id)
VALUES('00000000-0000-4000-8000-000000000002','00000000-0000-4000-8000-000000000011',
       'users/owner/0123456789abcdef0123456789abcdef','image','followers',now()+interval '24 hours','client-story-0001')
ON CONFLICT(author_id,client_story_id) WHERE client_story_id IS NOT NULL DO NOTHING;

INSERT INTO testagram_local.stories(id,author_id,media_key,media_type,visibility,expires_at,client_story_id)
VALUES('00000000-0000-4000-8000-000000000003','00000000-0000-4000-8000-000000000012',
       'users/other/0123456789abcdef0123456789abcdef','image','followers',now()+interval '24 hours','client-story-0001');

DO $assert$
DECLARE total BIGINT;
BEGIN
  SELECT count(*) INTO total FROM testagram_local.stories WHERE client_story_id='client-story-0001';
  IF total<>2 THEN RAISE EXCEPTION 'author-scoped story idempotency expected 2 rows, got %',total; END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname='testagram_local' AND indexname='social_stories_author_client_id_uidx') THEN
    RAISE EXCEPTION 'story idempotency unique index is missing';
  END IF;
END;
$assert$;
SQL

if psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "INSERT INTO testagram_local.stories(id,author_id,media_key,media_type,visibility,expires_at,client_story_id) VALUES('00000000-0000-4000-8000-000000000004','00000000-0000-4000-8000-000000000011','users/owner/0123456789abcdef0123456789abcdef','image','followers',now()+interval '24 hours','short')" >/dev/null 2>&1; then
  echo "ERROR: invalid short client_story_id was accepted"
  exit 1
fi

echo "PASS: story idempotency migration is replay-safe and unique per author."
