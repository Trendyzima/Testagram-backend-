-- Idempotency for client-created ephemeral stories.
BEGIN;

ALTER TABLE testagram_local.stories
  ADD COLUMN IF NOT EXISTS client_story_id TEXT;

DO $constraint$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conrelid='testagram_local.stories'::regclass
      AND conname='stories_client_story_id_length_check'
  ) THEN
    ALTER TABLE testagram_local.stories
      ADD CONSTRAINT stories_client_story_id_length_check
      CHECK (client_story_id IS NULL OR length(client_story_id) BETWEEN 8 AND 128) NOT VALID;
  END IF;
END;
$constraint$;

ALTER TABLE testagram_local.stories
  VALIDATE CONSTRAINT stories_client_story_id_length_check;

CREATE UNIQUE INDEX IF NOT EXISTS social_stories_author_client_id_uidx
  ON testagram_local.stories(author_id,client_story_id)
  WHERE client_story_id IS NOT NULL;

COMMENT ON COLUMN testagram_local.stories.client_story_id IS
  'Client-generated idempotency key scoped to the story author; prevents duplicate stories on retries.';

COMMIT;
