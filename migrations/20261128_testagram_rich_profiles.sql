-- Additive presentation fields for Testagram's hybrid social profile.
-- These are optional public profile facts, not identity-verification evidence.
BEGIN;

ALTER TABLE testagram_local.accounts
  ADD COLUMN IF NOT EXISTS headline TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS pronouns TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS profile_category TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS profile_fields JSONB NOT NULL DEFAULT '{}'::jsonb;

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='testagram_local.accounts'::regclass AND conname='testagram_local_accounts_headline_length') THEN
    ALTER TABLE testagram_local.accounts ADD CONSTRAINT testagram_local_accounts_headline_length CHECK (length(headline) <= 120) NOT VALID;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='testagram_local.accounts'::regclass AND conname='testagram_local_accounts_pronouns_length') THEN
    ALTER TABLE testagram_local.accounts ADD CONSTRAINT testagram_local_accounts_pronouns_length CHECK (length(pronouns) <= 40) NOT VALID;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='testagram_local.accounts'::regclass AND conname='testagram_local_accounts_profile_category_length') THEN
    ALTER TABLE testagram_local.accounts ADD CONSTRAINT testagram_local_accounts_profile_category_length CHECK (length(profile_category) <= 40) NOT VALID;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='testagram_local.accounts'::regclass AND conname='testagram_local_accounts_profile_fields_object') THEN
    ALTER TABLE testagram_local.accounts ADD CONSTRAINT testagram_local_accounts_profile_fields_object CHECK (jsonb_typeof(profile_fields)='object' AND octet_length(profile_fields::text) <= 4096) NOT VALID;
  END IF;
END $$;

ALTER TABLE testagram_local.accounts VALIDATE CONSTRAINT testagram_local_accounts_headline_length;
ALTER TABLE testagram_local.accounts VALIDATE CONSTRAINT testagram_local_accounts_pronouns_length;
ALTER TABLE testagram_local.accounts VALIDATE CONSTRAINT testagram_local_accounts_profile_category_length;
ALTER TABLE testagram_local.accounts VALIDATE CONSTRAINT testagram_local_accounts_profile_fields_object;

COMMIT;
