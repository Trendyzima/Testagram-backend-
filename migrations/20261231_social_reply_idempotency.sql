-- Durable, author-scoped idempotency for native Testagram replies.
-- Reply and retry record commit atomically; identical retries replay the same reply.
BEGIN;

CREATE TABLE IF NOT EXISTS testagram_local.reply_create_idempotency (
  author_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE CASCADE,
  key_hash TEXT NOT NULL CHECK (key_hash ~ '^[a-f0-9]{64}$'),
  request_hash TEXT NOT NULL CHECK (request_hash ~ '^[a-f0-9]{64}$'),
  reply_id UUID NOT NULL UNIQUE REFERENCES testagram_local.replies(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (author_id, key_hash)
);

CREATE INDEX IF NOT EXISTS testagram_local_reply_create_idempotency_created_idx
  ON testagram_local.reply_create_idempotency(created_at);

REVOKE ALL ON testagram_local.reply_create_idempotency FROM PUBLIC;
DO $grants$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    GRANT SELECT, INSERT ON testagram_local.reply_create_idempotency TO service_role;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT SELECT, INSERT ON testagram_local.reply_create_idempotency TO testagram_app;
  END IF;
END;
$grants$;

COMMIT;
