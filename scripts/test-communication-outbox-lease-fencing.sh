#!/usr/bin/env bash
set -Eeuo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
CREATE TABLE testagram_local.communication_outbox (
  id BIGSERIAL PRIMARY KEY,
  event_key TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL CHECK(status IN ('pending','processing','sent','failed','dead')),
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  claimed_by TEXT,
  lease_until TIMESTAMPTZ,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO testagram_local.communication_outbox(event_key,status,attempts,claimed_by,lease_until)
VALUES ('expired-event','processing',1,'dead-worker',now()-interval '1 minute');
SQL
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_communication_outbox_lease_fencing.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "UPDATE testagram_local.communication_outbox SET lease_token='old-lease-token' WHERE event_key='expired-event'"
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DO $verify$
DECLARE old_token TEXT; new_token TEXT; rows_changed BIGINT;
BEGIN
  SELECT lease_token INTO old_token FROM testagram_local.communication_outbox WHERE event_key='expired-event';
  IF old_token <> 'old-lease-token' THEN RAISE EXCEPTION 'fixture did not preserve the previous lease token'; END IF;

  UPDATE testagram_local.communication_outbox
  SET status='processing',claimed_by='new-worker',lease_token=gen_random_uuid()::text,
      lease_until=now()+interval '30 seconds',attempts=attempts+1
  WHERE status='processing' AND lease_until<now();
  GET DIAGNOSTICS rows_changed = ROW_COUNT;
  IF rows_changed<>1 THEN RAISE EXCEPTION 'expired processing row was not reclaimed'; END IF;

  SELECT lease_token INTO new_token FROM testagram_local.communication_outbox WHERE event_key='expired-event';
  IF new_token IS NULL OR length(new_token)<32 OR new_token='old-lease-token' THEN RAISE EXCEPTION 'reclaimed row has no fresh fencing token'; END IF;

  UPDATE testagram_local.communication_outbox SET status='sent'
  WHERE event_key='expired-event' AND claimed_by='dead-worker' AND lease_token='old-lease-token';
  GET DIAGNOSTICS rows_changed = ROW_COUNT;
  IF rows_changed<>0 THEN RAISE EXCEPTION 'stale worker unexpectedly acknowledged reclaimed row'; END IF;

  UPDATE testagram_local.communication_outbox SET status='sent'
  WHERE event_key='expired-event' AND claimed_by='new-worker' AND lease_token=new_token;
  GET DIAGNOSTICS rows_changed = ROW_COUNT;
  IF rows_changed<>1 THEN RAISE EXCEPTION 'current lease owner could not acknowledge event'; END IF;
END;
$verify$;
SQL
echo "PASS: expired communication outbox leases are reclaimable and stale worker acknowledgements are fenced."
