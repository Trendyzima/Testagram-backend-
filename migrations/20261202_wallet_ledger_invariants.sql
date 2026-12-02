-- Database-enforced double-entry invariants for internal wallet transfers.
-- Top-ups are external settlement credits and are deliberately not represented
-- as wallet_transfers; this invariant applies only to peer-to-peer transfers,
-- tips and superchats recorded in wallet_transfers.
BEGIN;

DO $preflight$
BEGIN
  IF to_regclass('testagram_local.wallet_transfers') IS NULL
     OR to_regclass('testagram_local.wallet_ledger_entries') IS NULL THEN
    RAISE EXCEPTION 'wallet_transfers and wallet_ledger_entries must exist before ledger invariant migration';
  END IF;
  IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_schema='testagram_local' AND table_name='wallet_ledger_entries' AND column_name='topup_id'
  ) THEN
    RAISE EXCEPTION 'wallet_ledger_entries.topup_id is required to distinguish external top-up credits from internal transfers';
  END IF;
END;
$preflight$;

DO $historical$
DECLARE invalid_transfers BIGINT;
BEGIN
  SELECT count(*) INTO invalid_transfers
  FROM testagram_local.wallet_transfers t
  LEFT JOIN LATERAL (
    SELECT count(*) AS entry_count,
      count(*) FILTER (WHERE direction='debit' AND user_id=t.sender_id AND amount=t.amount AND currency=t.currency) AS debit_count,
      count(*) FILTER (WHERE direction='credit' AND user_id=t.recipient_id AND amount=t.amount AND currency=t.currency) AS credit_count
    FROM testagram_local.wallet_ledger_entries l WHERE l.transfer_id=t.id
  ) ledger ON TRUE
  WHERE ledger.entry_count<>2 OR ledger.debit_count<>1 OR ledger.credit_count<>1;
  IF invalid_transfers<>0 THEN
    RAISE EXCEPTION 'wallet ledger invariant migration blocked: % historical transfers are not balanced',invalid_transfers;
  END IF;
END;
$historical$;

CREATE OR REPLACE FUNCTION testagram_local.assert_wallet_transfer_ledger_pair()
RETURNS trigger
LANGUAGE plpgsql
AS $function$
DECLARE
  transfer_id_value UUID;
  sender_value UUID;
  recipient_value UUID;
  amount_value NUMERIC(20,2);
  currency_value CHAR(3);
  entry_count BIGINT;
  debit_count BIGINT;
  credit_count BIGINT;
BEGIN
  IF TG_TABLE_NAME = 'wallet_transfers' THEN
    transfer_id_value := NEW.id;
  ELSE
    -- Safaricom/provider top-ups are external settlement credits, not
    -- peer-to-peer transfers. Their nullable transfer_id is paired with
    -- topup_id and is intentionally excluded from this two-sided invariant.
    IF NEW.transfer_id IS NULL THEN
      IF NEW.topup_id IS NOT NULL THEN
        RETURN NULL;
      END IF;
      RAISE EXCEPTION 'wallet ledger entry must reference a transfer or a verified top-up'
        USING ERRCODE='23514';
    END IF;
    transfer_id_value := NEW.transfer_id;
  END IF;

  SELECT sender_id,recipient_id,amount,currency
    INTO sender_value,recipient_value,amount_value,currency_value
    FROM testagram_local.wallet_transfers
    WHERE id=transfer_id_value;

  IF NOT FOUND THEN
    RAISE EXCEPTION 'wallet transfer % does not exist',transfer_id_value
      USING ERRCODE='23503';
  END IF;

  SELECT count(*),
         count(*) FILTER (WHERE direction='debit' AND user_id=sender_value
                           AND amount=amount_value AND currency=currency_value),
         count(*) FILTER (WHERE direction='credit' AND user_id=recipient_value
                           AND amount=amount_value AND currency=currency_value)
    INTO entry_count,debit_count,credit_count
    FROM testagram_local.wallet_ledger_entries
    WHERE transfer_id=transfer_id_value;

  IF entry_count<>2 OR debit_count<>1 OR credit_count<>1 THEN
    RAISE EXCEPTION 'wallet transfer % must commit exactly one matching sender debit and recipient credit (entries %, debits %, credits %)',
      transfer_id_value,entry_count,debit_count,credit_count
      USING ERRCODE='23514';
  END IF;
  RETURN NULL;
END;
$function$;

CREATE OR REPLACE FUNCTION testagram_local.reject_wallet_ledger_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $function$
BEGIN
  RAISE EXCEPTION 'wallet transfer and ledger records are immutable'
    USING ERRCODE='55000';
END;
$function$;

DROP TRIGGER IF EXISTS wallet_transfers_ledger_pair_check ON testagram_local.wallet_transfers;
CREATE CONSTRAINT TRIGGER wallet_transfers_ledger_pair_check
AFTER INSERT ON testagram_local.wallet_transfers
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION testagram_local.assert_wallet_transfer_ledger_pair();

DROP TRIGGER IF EXISTS wallet_ledger_entries_pair_check ON testagram_local.wallet_ledger_entries;
CREATE CONSTRAINT TRIGGER wallet_ledger_entries_pair_check
AFTER INSERT ON testagram_local.wallet_ledger_entries
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION testagram_local.assert_wallet_transfer_ledger_pair();

DROP TRIGGER IF EXISTS wallet_transfers_immutable ON testagram_local.wallet_transfers;
CREATE TRIGGER wallet_transfers_immutable
BEFORE UPDATE OR DELETE ON testagram_local.wallet_transfers
FOR EACH ROW EXECUTE FUNCTION testagram_local.reject_wallet_ledger_mutation();

DROP TRIGGER IF EXISTS wallet_ledger_entries_immutable ON testagram_local.wallet_ledger_entries;
CREATE TRIGGER wallet_ledger_entries_immutable
BEFORE UPDATE OR DELETE ON testagram_local.wallet_ledger_entries
FOR EACH ROW EXECUTE FUNCTION testagram_local.reject_wallet_ledger_mutation();

REVOKE ALL ON FUNCTION testagram_local.assert_wallet_transfer_ledger_pair() FROM PUBLIC;
REVOKE ALL ON FUNCTION testagram_local.reject_wallet_ledger_mutation() FROM PUBLIC;

COMMENT ON FUNCTION testagram_local.assert_wallet_transfer_ledger_pair() IS
  'Deferred commit-time check: every wallet transfer has exactly one equal sender debit and recipient credit in the same currency.';
COMMENT ON FUNCTION testagram_local.reject_wallet_ledger_mutation() IS
  'Wallet transfer and ledger rows are append-only and cannot be updated or deleted.';

COMMIT;
