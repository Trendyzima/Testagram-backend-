#!/usr/bin/env bash
set -Eeuo pipefail
: "${DATABASE_URL:?DATABASE_URL must point to an isolated disposable PostgreSQL 17 database}"
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
DROP SCHEMA IF EXISTS testagram_local CASCADE;
CREATE SCHEMA testagram_local;
CREATE TABLE testagram_local.wallet_transfers(
  id UUID PRIMARY KEY,
  sender_id UUID NOT NULL,
  recipient_id UUID NOT NULL,
  amount NUMERIC(20,2) NOT NULL CHECK(amount>0),
  currency CHAR(3) NOT NULL
);
CREATE TABLE testagram_local.wallet_ledger_entries(
  id BIGSERIAL PRIMARY KEY,
  transfer_id UUID REFERENCES testagram_local.wallet_transfers(id),
  topup_id UUID,
  user_id UUID NOT NULL,
  direction TEXT NOT NULL CHECK(direction IN ('debit','credit')),
  amount NUMERIC(20,2) NOT NULL CHECK(amount>0),
  currency CHAR(3) NOT NULL,
  UNIQUE(transfer_id,user_id,direction)
);
SQL
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_wallet_ledger_invariants.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f migrations/20261202_wallet_ledger_invariants.sql
psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
BEGIN;
INSERT INTO testagram_local.wallet_transfers VALUES
('00000000-0000-4000-8000-000000000001','00000000-0000-4000-8000-000000000011','00000000-0000-4000-8000-000000000012',25.00,'KES');
INSERT INTO testagram_local.wallet_ledger_entries(transfer_id,user_id,direction,amount,currency) VALUES
('00000000-0000-4000-8000-000000000001','00000000-0000-4000-8000-000000000011','debit',25.00,'KES'),
('00000000-0000-4000-8000-000000000001','00000000-0000-4000-8000-000000000012','credit',25.00,'KES');
COMMIT;
SQL

psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
-- External M-Pesa top-up credits have no peer transfer row and remain valid
-- when linked to their own verified topup_id.
INSERT INTO testagram_local.wallet_ledger_entries(transfer_id,topup_id,user_id,direction,amount,currency)
VALUES(NULL,'00000000-0000-4000-8000-000000000099','00000000-0000-4000-8000-000000000012','credit',100.00,'KES');
SQL

if psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
BEGIN;
INSERT INTO testagram_local.wallet_transfers VALUES
('00000000-0000-4000-8000-000000000002','00000000-0000-4000-8000-000000000011','00000000-0000-4000-8000-000000000012',25.00,'KES');
INSERT INTO testagram_local.wallet_ledger_entries(transfer_id,user_id,direction,amount,currency) VALUES
('00000000-0000-4000-8000-000000000002','00000000-0000-4000-8000-000000000011','debit',25.00,'KES');
COMMIT;
SQL
then
  echo "ERROR: unbalanced wallet transfer committed"
  exit 1
fi

if psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 <<'SQL'
BEGIN;
INSERT INTO testagram_local.wallet_transfers VALUES
('00000000-0000-4000-8000-000000000003','00000000-0000-4000-8000-000000000011','00000000-0000-4000-8000-000000000012',25.00,'KES');
INSERT INTO testagram_local.wallet_ledger_entries(transfer_id,user_id,direction,amount,currency) VALUES
('00000000-0000-4000-8000-000000000003','00000000-0000-4000-8000-000000000011','debit',25.00,'KES'),
('00000000-0000-4000-8000-000000000003','00000000-0000-4000-8000-000000000012','credit',24.00,'KES');
COMMIT;
SQL
then
  echo "ERROR: mismatched wallet ledger transfer committed"
  exit 1
fi

if psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "UPDATE testagram_local.wallet_ledger_entries SET amount=1 WHERE transfer_id='00000000-0000-4000-8000-000000000001'" >/dev/null 2>&1; then
  echo "ERROR: wallet ledger update unexpectedly succeeded"
  exit 1
fi
if psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -c "DELETE FROM testagram_local.wallet_transfers WHERE id='00000000-0000-4000-8000-000000000001'" >/dev/null 2>&1; then
  echo "ERROR: wallet transfer deletion unexpectedly succeeded"
  exit 1
fi
echo "PASS: wallet transfers require exactly one balanced debit/credit pair and are append-only."
