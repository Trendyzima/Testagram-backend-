#!/usr/bin/env bash
# Backup-first, explicitly authorized migration for Testagram rich profile fields.
# Existing PostgreSQL volumes do not replay docker-entrypoint-initdb.d mounts.
set -Eeuo pipefail
umask 077

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
compose_file="${COMPOSE_FILE:-$script_dir/docker-compose.yml}"
env_file="${ENV_FILE:-$script_dir/.env}"
backup_dir="${BACKUP_DIR:-$script_dir/backups}"
migration_file="/docker-entrypoint-initdb.d/065_testagram_rich_profiles.sql"

[[ -f "$compose_file" && -f "$env_file" ]] || {
  echo "Compose and .env files are required." >&2
  exit 1
}
for bin in docker pg_restore sha256sum; do
  command -v "$bin" >/dev/null 2>&1 || { echo "$bin is required." >&2; exit 1; }
done

docker compose --env-file "$env_file" -f "$compose_file" config -q
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"'
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres test -r "$migration_file"

schema_ready() {
  docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
    sh -ec 'psql -X -v ON_ERROR_STOP=1 -A -t -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "
      SELECT
        (SELECT count(*)=4 FROM information_schema.columns
         WHERE table_schema='''testagram_local'''
           AND table_name='''accounts'''
           AND column_name = ANY(ARRAY['''headline''','''pronouns''','''profile_category''','''profile_fields''']))
        AND
        (SELECT count(*)=4 FROM pg_constraint
         WHERE conrelid='''testagram_local.accounts'''::regclass
           AND conname = ANY(ARRAY[
             '''testagram_local_accounts_headline_length''',
             '''testagram_local_accounts_pronouns_length''',
             '''testagram_local_accounts_profile_category_length''',
             '''testagram_local_accounts_profile_fields_object'''
           ])
           AND convalidated)
    "'
  }
}

if [[ "$(schema_ready)" == "t" ]]; then
  echo "Testagram rich profile schema is already complete; no migration or backup was needed."
  exit 0
fi

mkdir -p "$backup_dir"
chmod 700 "$backup_dir"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup="$backup_dir/testagram-pre-rich-profiles-$stamp.dump"
checksum="$backup.sha256"

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_dump --format=custom --no-owner --no-acl -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > "$backup"
test -s "$backup"
pg_restore --list "$backup" >/dev/null
sha256sum "$backup" > "$checksum"
sha256sum -c "$checksum"
chmod 600 "$backup" "$checksum"
echo "Verified database backup: $backup"

if [[ "${CONFIRM_RICH_PROFILE_MIGRATION:-}" != "APPLY-TESTAGRAM-RICH-PROFILES" ]]; then
  echo "::error::Rich profile schema is incomplete. Backup verified; no migration applied. Re-run the production workflow with confirm_rich_profile_migration=true after reviewing the backup and migration plan."
  exit 1
fi

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /docker-entrypoint-initdb.d/065_testagram_rich_profiles.sql'

[[ "$(schema_ready)" == "t" ]] || {
  echo "Rich profile migration did not produce the expected columns and validated constraints." >&2
  exit 1
}
echo "Testagram rich profile schema applied and verified."
