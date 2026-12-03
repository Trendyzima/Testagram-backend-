-- Recover expired communication outbox claims and fence stale workers.
BEGIN;
ALTER TABLE testagram_local.communication_outbox
  ADD COLUMN IF NOT EXISTS lease_token TEXT;
CREATE INDEX IF NOT EXISTS testagram_local_communication_outbox_reclaim_idx
  ON testagram_local.communication_outbox(next_attempt_at,lease_until,created_at,id)
  WHERE status IN ('pending','failed','processing');
COMMIT;
