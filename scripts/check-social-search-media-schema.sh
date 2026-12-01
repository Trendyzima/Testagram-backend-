#!/usr/bin/env bash
# Read-only preflight for the media metadata/replica dependencies used by
# cmd/api/feed_home.go when posts-search results contain media IDs.
# This script never starts containers, applies migrations, or changes PostgreSQL.
set -Eeuo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
compose_file="${COMPOSE_FILE:-$script_dir/../deploy/self-hosted/docker-compose.yml}"
env_file="${ENV_FILE:-$script_dir/../deploy/self-hosted/.env}"

[[ -f "$compose_file" && -f "$env_file" ]] || {
  echo "FAIL: Backend Compose file and .env are required." >&2
  exit 2
}
command -v docker >/dev/null 2>&1 || {
  echo "FAIL: docker is required." >&2
  exit 2
}

docker compose --env-file "$env_file" -f "$compose_file" config -q
docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"' >/dev/null

gaps="$(
  docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
    sh -ec 'psql -X -v ON_ERROR_STOP=1 -A -t -U "$POSTGRES_USER" -d "$POSTGRES_DB"' <<'SQL'
WITH required_relations(name) AS (
  VALUES
    ('testagram_media.assets'),
    ('testagram_media.storage_replicas')
),
required_columns(table_name, column_name) AS (
  VALUES
    ('testagram_media.assets','object_key'),
    ('testagram_media.assets','owner_id'),
    ('testagram_media.assets','visibility'),
    ('testagram_media.assets','content_type'),
    ('testagram_media.assets','storage_namespace'),
    ('testagram_media.assets','storage_provider'),
    ('testagram_media.assets','status'),
    ('testagram_media.assets','checksum_sha256'),
    ('testagram_media.storage_replicas','object_key'),
    ('testagram_media.storage_replicas','provider'),
    ('testagram_media.storage_replicas','state')
),
required_types(table_name,column_name,formatted_type) AS (
  VALUES
    ('testagram_media.assets','object_key','text'),
    ('testagram_media.assets','owner_id','text'),
    ('testagram_media.assets','visibility','text'),
    ('testagram_media.assets','content_type','text'),
    ('testagram_media.assets','status','text'),
    ('testagram_media.storage_replicas','object_key','text'),
    ('testagram_media.storage_replicas','provider','text'),
    ('testagram_media.storage_replicas','state','text')
),
gaps AS (
  SELECT 'missing relation: ' || name AS gap
  FROM required_relations
  WHERE to_regclass(name) IS NULL
  UNION ALL
  SELECT 'missing column: ' || table_name || '.' || column_name
  FROM required_columns
  WHERE to_regclass(table_name) IS NOT NULL
    AND NOT EXISTS (
      SELECT 1 FROM pg_attribute
      WHERE attrelid=to_regclass(table_name)
        AND attname=column_name
        AND attnum>0
        AND NOT attisdropped
    )
  UNION ALL
  SELECT 'wrong column type: ' || table_name || '.' || column_name || ' expected ' || formatted_type
  FROM required_types
  WHERE to_regclass(table_name) IS NOT NULL
    AND NOT EXISTS (
      SELECT 1 FROM pg_attribute
      WHERE attrelid=to_regclass(table_name)
        AND attname=column_name
        AND attnum>0
        AND NOT attisdropped
        AND format_type(atttypid,atttypmod)=formatted_type
    )
  UNION ALL
  SELECT 'missing schema USAGE privilege: ' || current_user
  WHERE to_regclass('testagram_media.assets') IS NOT NULL
    AND NOT has_schema_privilege(current_user,'testagram_media','USAGE')
  UNION ALL
  SELECT 'missing SELECT privilege: ' || name
  FROM required_relations
  WHERE to_regclass(name) IS NOT NULL
    AND NOT has_table_privilege(current_user,name,'SELECT')
)
SELECT gap FROM gaps ORDER BY gap;
SQL
)"

if [[ -n "$(printf '%s' "$gaps" | tr -d '[:space:]')" ]]; then
  printf 'FAIL: posts-search media metadata schema is incomplete for the configured PostgreSQL role.\n%s\n' "$gaps" >&2
  exit 1
fi

echo "PASS: posts-search media metadata/replica relations, columns and SELECT privileges are present."
