#!/usr/bin/env bash
set -euo pipefail

# Existing PostgreSQL volumes do not rerun docker-entrypoint-initdb.d mounts.
# Back up and verify the current database before applying wallet migrations.
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
compose_file="${COMPOSE_FILE:-$script_dir/docker-compose.yml}"
env_file="${ENV_FILE:-$script_dir/.env}"
backup_dir="${BACKUP_DIR:-$script_dir/backups}"
if [[ ! -f "$env_file" ]]; then
  echo "Missing $env_file; configure the self-hosted environment first." >&2
  exit 1
fi
mkdir -p "$backup_dir"
chmod 700 "$backup_dir"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup="$backup_dir/testagram-pre-wallet-migrations-$stamp.dump"
checksum="$backup.sha256"

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_dump -Fc -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > "$backup"
test -s "$backup"
sha256sum "$backup" > "$checksum"
sha256sum -c "$checksum"
docker run --rm -v "$backup_dir:/backup:ro" postgres:17-alpine pg_restore --list "/backup/$(basename "$backup")" >/dev/null

echo "Verified pre-migration backup: $backup"
echo "SHA-256: $(cut -d ' ' -f1 "$checksum")"
read -r -p "Type APPLY-WALLET-MIGRATIONS to apply wallet, M-Pesa top-up and ledger migrations: " confirm
if [[ "$confirm" != "APPLY-WALLET-MIGRATIONS" ]]; then
  echo "Cancelled. Backup retained; no migrations were applied."
  exit 0
fi

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /docker-entrypoint-initdb.d/068_wallet_audio_spaces.sql'
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /docker-entrypoint-initdb.d/069_wallet_mpesa_topups.sql'

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT to_regclass('\''testagram_local.wallets'\'') IS NOT NULL AND to_regclass('\''testagram_local.wallet_transfers'\'') IS NOT NULL AND to_regclass('\''testagram_local.wallet_ledger_entries'\'') IS NOT NULL AND to_regclass('\''testagram_local.wallet_topups'\'') IS NOT NULL AND EXISTS (SELECT 1 FROM pg_constraint WHERE conname='\''wallet_transactions_transfer_or_topup_check'\'') AND EXISTS (SELECT 1 FROM pg_constraint WHERE conname='\''wallet_ledger_transfer_or_topup_check'\'')" ' \
  | grep -qx t

echo "Wallet, audio Spaces, M-Pesa top-ups and wallet ledger migrations applied and verified."
echo "Provider settlement still requires live Safaricom credentials, callback verification and reconciliation acceptance.";
