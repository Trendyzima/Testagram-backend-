-- Add a separate push preference for marketplace and order lifecycle events.
-- Existing users retain the enabled-by-default behavior; this is additive and safe
-- for installations that have already applied the unified notification engine.
BEGIN;

ALTER TABLE testagram_local.notification_preferences
  ADD COLUMN IF NOT EXISTS push_commerce_enabled BOOLEAN NOT NULL DEFAULT TRUE;

COMMIT;
