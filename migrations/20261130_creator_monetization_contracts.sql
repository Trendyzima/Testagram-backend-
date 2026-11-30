-- Creator subscriptions, auditable revenue, payout reservations and ad campaign contracts.
BEGIN;

ALTER TABLE testagram_local.wallets
  ADD COLUMN IF NOT EXISTS reserved_balance NUMERIC(20,2) NOT NULL DEFAULT 0;
ALTER TABLE testagram_local.wallets
  DROP CONSTRAINT IF EXISTS wallets_reserved_balance_check;
ALTER TABLE testagram_local.wallets
  ADD CONSTRAINT wallets_reserved_balance_check
  CHECK (reserved_balance >= 0 AND reserved_balance <= balance);

ALTER TABLE testagram_local.wallet_transfers
  DROP CONSTRAINT IF EXISTS wallet_transfers_kind_check;
ALTER TABLE testagram_local.wallet_transfers
  ADD CONSTRAINT wallet_transfers_kind_check
  CHECK (kind IN ('transfer','tip','superchat','subscription'));

ALTER TABLE testagram_local.wallet_transactions
  DROP CONSTRAINT IF EXISTS wallet_transactions_kind_check;
ALTER TABLE testagram_local.wallet_transactions
  ADD CONSTRAINT wallet_transactions_kind_check
  CHECK (kind IN ('transfer_out','transfer_in','tip_out','tip_in','superchat_out','superchat_in','subscription_out','subscription_in'));

CREATE TABLE IF NOT EXISTS testagram_local.creator_subscription_plans (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id UUID NOT NULL UNIQUE REFERENCES testagram_local.accounts(user_id) ON DELETE CASCADE,
  title TEXT NOT NULL DEFAULT 'Creator subscription' CHECK (length(btrim(title)) BETWEEN 3 AND 80),
  description TEXT NOT NULL DEFAULT '' CHECK (length(description) <= 1000),
  monthly_price NUMERIC(20,2) NOT NULL CHECK (monthly_price > 0 AND monthly_price <= 1000000),
  currency CHAR(3) NOT NULL DEFAULT 'KES' CHECK (currency='KES'),
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS testagram_local.creator_subscriptions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  subscriber_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE RESTRICT,
  creator_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE RESTRICT,
  plan_id UUID NOT NULL REFERENCES testagram_local.creator_subscription_plans(id) ON DELETE RESTRICT,
  transfer_id UUID NOT NULL UNIQUE REFERENCES testagram_local.wallet_transfers(id) ON DELETE RESTRICT,
  amount NUMERIC(20,2) NOT NULL CHECK (amount > 0),
  currency CHAR(3) NOT NULL DEFAULT 'KES' CHECK (currency='KES'),
  status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','cancelled','expired')),
  current_period_start TIMESTAMPTZ NOT NULL,
  current_period_end TIMESTAMPTZ NOT NULL,
  cancelled_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (subscriber_id <> creator_id),
  CHECK (current_period_end > current_period_start),
  UNIQUE(subscriber_id,creator_id)
);
CREATE INDEX IF NOT EXISTS creator_subscriptions_creator_active_idx
  ON testagram_local.creator_subscriptions(creator_id,current_period_end DESC)
  WHERE status='active';
CREATE INDEX IF NOT EXISTS creator_subscriptions_subscriber_idx
  ON testagram_local.creator_subscriptions(subscriber_id,created_at DESC);

CREATE TABLE IF NOT EXISTS testagram_local.creator_revenue_ledger (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE RESTRICT,
  source_type TEXT NOT NULL CHECK (source_type IN ('tip','superchat','subscription','ad_share')),
  source_id UUID NOT NULL,
  gross_amount NUMERIC(20,2) NOT NULL CHECK (gross_amount > 0),
  platform_fee_amount NUMERIC(20,2) NOT NULL DEFAULT 0 CHECK (platform_fee_amount >= 0),
  net_amount NUMERIC(20,2) NOT NULL CHECK (net_amount >= 0),
  currency CHAR(3) NOT NULL DEFAULT 'KES' CHECK (currency='KES'),
  status TEXT NOT NULL DEFAULT 'available' CHECK (status IN ('available','held','paid','reversed')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (gross_amount = platform_fee_amount + net_amount),
  UNIQUE(source_type,source_id)
);
CREATE INDEX IF NOT EXISTS creator_revenue_ledger_creator_idx
  ON testagram_local.creator_revenue_ledger(creator_id,created_at DESC);

-- Backfill already-settled creator tips and Super Chats into the new revenue ledger.
INSERT INTO testagram_local.creator_revenue_ledger
  (creator_id,source_type,source_id,gross_amount,platform_fee_amount,net_amount,currency,status)
SELECT recipient_id,kind,id,amount,0,amount,currency,'available'
FROM testagram_local.wallet_transfers
WHERE kind IN ('tip','superchat')
ON CONFLICT(source_type,source_id) DO NOTHING;

CREATE TABLE IF NOT EXISTS testagram_local.creator_payout_accounts (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE CASCADE,
  provider TEXT NOT NULL DEFAULT 'mpesa' CHECK (provider='mpesa'),
  phone_ciphertext BYTEA NOT NULL,
  phone_nonce BYTEA NOT NULL,
  phone_fingerprint BYTEA NOT NULL,
  phone_last4 CHAR(4) NOT NULL,
  verification_status TEXT NOT NULL DEFAULT 'pending' CHECK (verification_status IN ('pending','verified','rejected')),
  is_default BOOLEAN NOT NULL DEFAULT TRUE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE(creator_id,phone_fingerprint)
);
CREATE INDEX IF NOT EXISTS creator_payout_accounts_creator_idx
  ON testagram_local.creator_payout_accounts(creator_id,created_at DESC);

CREATE TABLE IF NOT EXISTS testagram_local.creator_payout_requests (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE RESTRICT,
  payout_account_id UUID NOT NULL REFERENCES testagram_local.creator_payout_accounts(id) ON DELETE RESTRICT,
  amount NUMERIC(20,2) NOT NULL CHECK (amount > 0),
  currency CHAR(3) NOT NULL DEFAULT 'KES' CHECK (currency='KES'),
  status TEXT NOT NULL DEFAULT 'requested' CHECK (status IN ('requested','approved','processing','paid','failed','cancelled')),
  idempotency_key TEXT NOT NULL CHECK (length(idempotency_key) BETWEEN 8 AND 128),
  request_hash CHAR(64) NOT NULL,
  provider_reference TEXT NOT NULL DEFAULT '',
  failure_code TEXT NOT NULL DEFAULT '',
  requested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  reviewed_at TIMESTAMPTZ,
  settled_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE(creator_id,idempotency_key)
);
CREATE INDEX IF NOT EXISTS creator_payout_requests_creator_idx
  ON testagram_local.creator_payout_requests(creator_id,requested_at DESC);

CREATE TABLE IF NOT EXISTS testagram_local.ad_campaigns (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  advertiser_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE RESTRICT,
  name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 3 AND 100),
  creative_url TEXT NOT NULL CHECK (length(creative_url) BETWEEN 12 AND 2048),
  destination_url TEXT NOT NULL CHECK (length(destination_url) BETWEEN 12 AND 2048),
  placement TEXT NOT NULL CHECK (placement IN ('feed','video','story','search')),
  bid_type TEXT NOT NULL CHECK (bid_type IN ('cpm','cpc')),
  bid_amount NUMERIC(20,2) NOT NULL CHECK (bid_amount > 0 AND bid_amount <= 1000000),
  total_budget NUMERIC(20,2) NOT NULL CHECK (total_budget > 0 AND total_budget <= 1000000),
  reserved_budget NUMERIC(20,2) NOT NULL DEFAULT 0 CHECK (reserved_budget >= 0 AND reserved_budget <= total_budget),
  daily_budget NUMERIC(20,2) NOT NULL CHECK (daily_budget > 0 AND daily_budget <= total_budget),
  currency CHAR(3) NOT NULL DEFAULT 'KES' CHECK (currency='KES'),
  status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','pending_review','approved','active','paused','completed','rejected','cancelled')),
  review_note TEXT NOT NULL DEFAULT '' CHECK (length(review_note) <= 1000),
  reviewed_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ad_campaigns_advertiser_idx
  ON testagram_local.ad_campaigns(advertiser_id,created_at DESC);
CREATE INDEX IF NOT EXISTS ad_campaigns_review_queue_idx
  ON testagram_local.ad_campaigns(created_at)
  WHERE status='pending_review';

REVOKE ALL ON testagram_local.creator_subscription_plans,testagram_local.creator_subscriptions,
  testagram_local.creator_revenue_ledger,testagram_local.creator_payout_accounts,
  testagram_local.creator_payout_requests,testagram_local.ad_campaigns FROM PUBLIC;

DO $grants$
BEGIN
  IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='testagram_app') THEN
    GRANT SELECT,INSERT,UPDATE ON testagram_local.creator_subscription_plans,
      testagram_local.creator_subscriptions TO testagram_app;
    GRANT SELECT,INSERT ON testagram_local.ad_campaigns TO testagram_app;
    GRANT SELECT,INSERT ON testagram_local.creator_revenue_ledger,
      testagram_local.creator_payout_requests,testagram_local.creator_payout_accounts TO testagram_app;
    GRANT UPDATE (phone_ciphertext,phone_nonce,phone_last4,is_default,updated_at)
      ON testagram_local.creator_payout_accounts TO testagram_app;
    GRANT UPDATE (status,reserved_budget,updated_at)
      ON testagram_local.ad_campaigns TO testagram_app;
  END IF;
  IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='service_role') THEN
    GRANT SELECT,INSERT,UPDATE ON testagram_local.creator_subscription_plans,
      testagram_local.creator_subscriptions,testagram_local.creator_payout_accounts,
      testagram_local.creator_payout_requests,testagram_local.ad_campaigns TO service_role;
    GRANT SELECT,INSERT ON testagram_local.creator_revenue_ledger TO service_role;
  END IF;
END;
$grants$;

COMMIT;
