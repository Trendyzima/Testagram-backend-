#!/usr/bin/env bash
# Apply only the additive native push-attempt ledger to an existing PostgreSQL volume.
# This is never invoked by ordinary deployment or container startup.
set -Eeuo pipefail
umask 077

script_dir="$(cd -- "$(dirname -- "\${BASH_SOURCE[0]}")" && pwd)"
compose_file="\${COMPOSE_FILE:-$script_dir/docker-compose.yml}"
env_file="\${ENV_FILE:-$script_dir/.env}"
backup_dir="\${BACKUP_DIR:-$script_dir/backups}"
migration="20261130_notification_push_attempts.sql"

[[ "\${CONFIRM_NOTIFICATION_PUSH_MIGRATION:-}" == "APPLY-NOTIFICATION-PUSH-MIGRATION" ]] || {
  echo "Set CONFIRM_NOTIFICATION_PUSH_MIGRATION=APPLY-NOTIFICATION-PUSH-MIGRATION after reviewing the additive migration." >&2
  exit 1
}
[[ -f "$compose_file" && -f "$env_file" ]] || { echo "Compose and .env are required." >&2; exit 1; }
for bin in docker pg_restore sha256sum; do command -v "$bin" >/dev/null || { echo "$bin is required." >&2; exit 1; }; done

docker compose --env-file "$env_file" -f "$compose_file" config -q
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"'
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  test -r "/docker-entrypoint-initdb.d/066_notification_push_attempts.sql"

existing="$(docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -X -A -t -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "SELECT to_regclass('\''testagram_local.notification_push_attempts'\'') IS NOT NULL"')"
if [[ "$existing" == "t" ]]; then
  echo "Push-attempt table already exists; no migration applied."
  exit 0
fi

mkdir -p "$backup_dir"
chmod 700 "$backup_dir"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup="$backup_dir/testagram-pre-push-attempts-$stamp.dump"
checksum="$backup.sha256"
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_dump --format=custom --no-owner --no-acl -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > "$backup"
test -s "$backup"
pg_restore --list "$backup" >/dev/null
sha256sum "$backup" > "$checksum"
sha256sum -c "$checksum"
chmod 600 "$backup" "$checksum"
echo "Verified pre-migration backup: $backup"

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /docker-entrypoint-initdb.d/066_notification_push_attempts.sql'

verified="$(docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -X -A -t -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "SELECT to_regclass('\''testagram_local.notification_push_attempts'\'') IS NOT NULL"')"
[[ "$verified" == "t" ]] || { echo "Push-attempt schema verification failed." >&2; exit 1; }
echo "Native push-attempt migration applied and verified. Dispatcher remains disabled until provider credentials and real-device acceptance are approved."
