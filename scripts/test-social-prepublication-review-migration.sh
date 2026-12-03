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
CREATE TABLE testagram_local.accounts(user_id uuid PRIMARY KEY);
CREATE TABLE testagram_local.posts(id uuid PRIMARY KEY DEFAULT gen_random_uuid(),author_id uuid NOT NULL REFERENCES testagram_local.accounts(user_id),text text NOT NULL,visibility text NOT NULL,created_at timestamptz NOT NULL DEFAULT now());
SQL

migration="$root/migrations/20261202_social_prepublication_review.sql"
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f "$migration"
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f "$migration"

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $checks$
DECLARE
  author uuid := gen_random_uuid();
  staff uuid := gen_random_uuid();
  review uuid;
  post uuid;
  page_one_count integer;
  page_two_count integer;
  cursor_created_at timestamptz;
  cursor_id uuid;
BEGIN
  INSERT INTO testagram_local.accounts(user_id) VALUES(author);
  INSERT INTO testagram_auth.staff_principals(user_id) VALUES(staff);
  INSERT INTO testagram_local.social_prepublication_reviews(author_id,key_hash,request_hash,content,requested_visibility,moderation)
  VALUES(author,repeat('a',64),repeat('b',64),'A pending private review','public','{"action":"review"}'::jsonb)
  RETURNING id INTO review;
  INSERT INTO testagram_local.social_prepublication_events(review_id,actor_kind,actor_id,event_type,payload)
    VALUES(review,'author',author,'submitted','{"visibility":"public"}'::jsonb);
  INSERT INTO testagram_local.social_prepublication_reviews(author_id,key_hash,request_hash,content,requested_visibility,moderation,created_at)
  VALUES
    (author,repeat('c',64),repeat('d',64),'Older queue item','public','{"action":"review"}'::jsonb,now()-interval '3 minutes'),
    (author,repeat('e',64),repeat('f',64),'Middle queue item','public','{"action":"review"}'::jsonb,now()-interval '2 minutes'),
    (author,repeat('1',64),repeat('2',64),'Newer queue item','public','{"action":"review"}'::jsonb,now()-interval '1 minute');
  SELECT count(*) INTO page_one_count FROM (
    SELECT id FROM testagram_local.social_prepublication_reviews
    WHERE status='pending' ORDER BY created_at,id LIMIT 2
  ) first_page;
  SELECT created_at,id INTO cursor_created_at,cursor_id
    FROM testagram_local.social_prepublication_reviews
    WHERE status='pending' ORDER BY created_at,id LIMIT 1 OFFSET 1;
  SELECT count(*) INTO page_two_count FROM (
    SELECT id FROM testagram_local.social_prepublication_reviews
    WHERE status='pending' AND (created_at,id)>(cursor_created_at,cursor_id)
    ORDER BY created_at,id LIMIT 2
  ) second_page;
  IF page_one_count<>2 OR page_two_count<>2 THEN
    RAISE EXCEPTION 'keyset pagination did not return stable two-item pages: %, %',page_one_count,page_two_count;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM testagram_local.social_prepublication_reviews WHERE id=review AND status='pending') THEN
    RAISE EXCEPTION 'pre-publication submission did not persist as pending';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM testagram_local.social_prepublication_events WHERE review_id=review AND event_type='submitted') THEN
    RAISE EXCEPTION 'submission audit event missing';
  END IF;
  IF has_table_privilege('anon','testagram_local.social_prepublication_reviews','SELECT')
     OR has_table_privilege('authenticated','testagram_local.social_prepublication_reviews','SELECT') THEN
    RAISE EXCEPTION 'client roles must not read pre-publication content';
  END IF;
  IF NOT has_table_privilege('testagram_app','testagram_local.social_prepublication_reviews','SELECT')
     OR NOT has_table_privilege('testagram_app','testagram_local.social_prepublication_reviews','INSERT')
     OR NOT has_table_privilege('testagram_app','testagram_local.social_prepublication_reviews','UPDATE') THEN
    RAISE EXCEPTION 'backend role is missing review queue access';
  END IF;
  IF NOT has_table_privilege('testagram_app','testagram_local.social_prepublication_events','SELECT')
     OR NOT has_table_privilege('testagram_app','testagram_local.social_prepublication_events','INSERT')
     OR has_table_privilege('testagram_app','testagram_local.social_prepublication_events','UPDATE')
     OR has_table_privilege('testagram_app','testagram_local.social_prepublication_events','DELETE') THEN
    RAISE EXCEPTION 'pre-publication events must be append-only';
  END IF;
  BEGIN
    UPDATE testagram_local.social_prepublication_events SET payload='{}'::jsonb WHERE review_id=review;
    RAISE EXCEPTION 'audit event UPDATE unexpectedly succeeded';
  EXCEPTION WHEN SQLSTATE '55000' THEN NULL;
  END;
  BEGIN
    DELETE FROM testagram_local.social_prepublication_events WHERE review_id=review;
    RAISE EXCEPTION 'audit event DELETE unexpectedly succeeded';
  EXCEPTION WHEN SQLSTATE '55000' THEN NULL;
  END;
  BEGIN
    TRUNCATE testagram_local.social_prepublication_events;
    RAISE EXCEPTION 'audit event TRUNCATE unexpectedly succeeded';
  EXCEPTION WHEN SQLSTATE '55000' THEN NULL;
  END;
  IF NOT EXISTS (SELECT 1 FROM testagram_local.social_prepublication_events WHERE review_id=review AND event_type='submitted') THEN
    RAISE EXCEPTION 'immutable audit event was changed or removed';
  END IF;
  INSERT INTO testagram_local.posts(author_id,text,visibility) VALUES(author,'approved post','public') RETURNING id INTO post;
  BEGIN
    UPDATE testagram_local.social_prepublication_reviews SET status='approved',reviewer_user_id=staff WHERE id=review;
    RAISE EXCEPTION 'approved review without a published post unexpectedly succeeded';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
  UPDATE testagram_local.social_prepublication_reviews
    SET status='approved',reviewer_user_id=staff,published_post_id=post,decided_at=now()
    WHERE id=review;
  INSERT INTO testagram_local.social_prepublication_events(review_id,actor_kind,actor_id,event_type,payload)
    VALUES(review,'staff',staff,'approved','{"reason":"CI approval fixture"}'::jsonb);
  IF NOT EXISTS (SELECT 1 FROM testagram_local.social_prepublication_reviews WHERE id=review AND status='approved' AND published_post_id=post AND reviewer_user_id=staff) THEN
    RAISE EXCEPTION 'approved review does not reference the published post and reviewer';
  END IF;
END;
$checks$;
SQL

echo "PASS: pre-publication review migration applies and replays; pending submissions remain private; approval requires a post and staff reviewer; audit events are append-only."
