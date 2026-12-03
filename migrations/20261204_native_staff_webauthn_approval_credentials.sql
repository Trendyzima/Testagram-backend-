-- Persist the exact WebAuthn ceremony identity used by each native staff approval.
-- This is additive for databases where the dual-control migration was already attempted.
BEGIN;

ALTER TABLE testagram_auth.native_sensitive_action_approvals
  ADD COLUMN IF NOT EXISTS webauthn_rpid TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS webauthn_credential_id BYTEA NOT NULL DEFAULT ''::bytea;

COMMENT ON COLUMN testagram_auth.native_sensitive_action_approvals.webauthn_rpid IS
  'Relying-party ID verified during the approver WebAuthn ceremony.';
COMMENT ON COLUMN testagram_auth.native_sensitive_action_approvals.webauthn_credential_id IS
  'Exact credential identifier used for the approver WebAuthn ceremony.';

COMMIT;
