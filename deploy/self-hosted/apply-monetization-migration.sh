#!/usr/bin/env bash
set -euo pipefail

compose_file="${COMPOSE_FILE:-deploy/self-hosted/docker-compose.yml}"
env_file="${ENV_FILE:-deploy/self-hosted/.env}"
backup_dir="${BACKUP_DIR:-deploy/self-hosted/backups}"
confirmation="${CONFIRM_MONETIZATION_MIGRATION:-}"

if [[ "$confirmation" != "APPLY-CREATOR-MONETIZATION-20261130" ]]; then
  echo "Refusing to apply creator monetization migration without explicit confirmation." >&2
  echo "Set CONFIRM_MONETIZATION_MIGRATION=APPLY-CREATOR-MONETIZATION-20261130." >&2
  exit 2
fi
if [[ ! -f "$compose_file" || ! -f "$env_file" ]]; then
  echo "Compose file or environment file is missing." >&2
  exit 2
fi

mkdir -p "$backup_dir"
timestamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup="$backup_dir/testagram-before-monetization-$timestamp.dump"
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_dump -Fc -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > "$backup"
test -s "$backup"
sha256sum "$backup"
pg_restore --list "$backup" >/dev/null

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /docker-entrypoint-initdb.d/068_creator_monetization_contracts.sql'

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT
    to_regclass('\''testagram_local.creator_subscription_plans'\'') IS NOT NULL
    AND to_regclass('\''testagram_local.creator_subscriptions'\'') IS NOT NULL
    AND to_regclass('\''testagram_local.creator_revenue_ledger'\'') IS NOT NULL
    AND to_regclass('\''testagram_local.creator_payout_accounts'\'') IS NOT NULL
    AND to_regclass('\''testagram_local.creator_payout_requests'\'') IS NOT NULL
    AND to_regclass('\''testagram_local.ad_campaigns'\'') IS NOT NULL
    AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='\''testagram_local'\'' AND table_name='\''wallets'\'' AND column_name='\''reserved_balance'\'')"' \
  | grep -qx t

echo "Creator subscription, revenue, payout-reservation and advertising campaign contracts are installed."
echo "Backup: $backup"
echo "Restart the Backend service after applying the migration."
