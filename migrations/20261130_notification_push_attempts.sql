-- Per-device durable attempts for the native FCM/APNs dispatcher.
-- Delivery state is never marked sent merely because an event was enqueued.
BEGIN;

CREATE TABLE IF NOT EXISTS testagram_local.notification_push_attempts (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  delivery_id UUID NOT NULL REFERENCES testagram_local.notification_deliveries(id) ON DELETE CASCADE,
  device_id UUID NOT NULL REFERENCES testagram_local.push_devices(id) ON DELETE CASCADE,
  status TEXT NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending','processing','failed','sent','dead','uncertain','cancelled')),
  attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  lease_token TEXT,
  lease_expires_at TIMESTAMPTZ,
  provider_message_id TEXT NOT NULL DEFAULT '',
  last_error_code TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE(delivery_id,device_id)
);

CREATE INDEX IF NOT EXISTS notification_push_attempts_claim
  ON testagram_local.notification_push_attempts(available_at,created_at,id)
  WHERE status IN ('pending','failed');
CREATE INDEX IF NOT EXISTS notification_push_attempts_expired_lease
  ON testagram_local.notification_push_attempts(lease_expires_at)
  WHERE status='processing';
CREATE INDEX IF NOT EXISTS notification_push_attempts_delivery
  ON testagram_local.notification_push_attempts(delivery_id,status);

REVOKE ALL ON testagram_local.notification_push_attempts FROM PUBLIC;
DO $grants$
BEGIN
  IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT SELECT,INSERT,UPDATE,DELETE ON testagram_local.notification_push_attempts TO testagram_app;
  END IF;
  IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    GRANT SELECT,INSERT,UPDATE,DELETE ON testagram_local.notification_push_attempts TO service_role;
  END IF;
END;
$grants$;

COMMIT;
