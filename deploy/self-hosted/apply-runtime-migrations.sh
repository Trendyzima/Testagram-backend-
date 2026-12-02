#!/usr/bin/env bash
set -euo pipefail

# Apply runtime migrations omitted from the historical self-hosted init chain.
# Existing PostgreSQL volumes never replay docker-entrypoint-initdb.d mounts.
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "$script_dir/../.." && pwd)"
compose_file="${COMPOSE_FILE:-$script_dir/docker-compose.yml}"
env_file="${ENV_FILE:-$script_dir/.env}"
backup_dir="${BACKUP_DIR:-$script_dir/backups}"
if [[ ! -f "$env_file" ]]; then
  echo "Missing $env_file; configure the self-hosted environment first." >&2
  exit 1
fi
mkdir -p "$backup_dir"
chmod 700 "$backup_dir"
backup_dir="$(realpath "$backup_dir")"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup="$backup_dir/testagram-pre-runtime-migrations-$stamp.dump"
checksum="$backup.sha256"

docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'pg_dump -Fc -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > "$backup"
test -s "$backup"
sha256sum "$backup" > "$checksum"
sha256sum -c "$checksum"
docker run --rm -v "$backup_dir:/backup:ro" postgres:17-alpine \
  pg_restore --list "/backup/$(basename "$backup")" >/dev/null

echo "Verified pre-migration backup: $backup"
echo "SHA-256: $(cut -d ' ' -f1 "$checksum")"
read -r -p "Type APPLY-RUNTIME-MIGRATIONS to apply prerequisite schemas, social data policies, messaging, notifications, polls, TV, media, wallet invariants and the least-privilege runtime database role: " confirm
if [[ "$confirm" != "APPLY-RUNTIME-MIGRATIONS" ]]; then
  echo "Cancelled. Backup retained; no migrations were applied."
  exit 0
fi

migrations=(
  # Owning schemas first. The RLS/ledger migrations below must never precede these.
  20261106_social_core.sql
  20261109_threads_browsing_history.sql
  20261109_thread_interactions.sql
  20261108_testagram_polls.sql
  20261120_social_platform_product_foundation.sql
  20261201_social_safety_lifecycle.sql
  20261108_communication_core.sql
  20261122_communication_media_encryption_truth.sql
  20261125_unverified_communication_e2ee_fail_closed.sql
  20261126_unified_notification_engine.sql
  20261130_notification_push_attempts.sql
  20261106_tv_health_postgres.sql
  20261114_tv_channel_catalog.sql
  20261111_media_replica_ledger.sql
  20261112_media_replication_outbox.sql
  20261112_fresh_media_owner_keys.sql
  20261114_media_replication_publication_gate.sql
  20261130_media_replica_readiness_recovery.sql
  20261108_wallet_audio_spaces.sql
  20261108_wallet_mpesa_topups.sql

  # Enforcement and invariant migrations run only after every owned table exists.
  20261202_client_backend_rls_policies.sql
  20261202_social_moderation_visibility_guard.sql
  20261202_social_moderation_audit_immutability.sql
  20261202_social_moderation_audit_immutability.sql
  20261202_social_product_backend_rls.sql
  20261202_story_idempotency.sql
  20261202_communication_wallet_notification_rls.sql
  20261202_communication_outbox_lease_fencing.sql
  20261202_wallet_ledger_invariants.sql

  # Must be last: grants and RLS policies are applied across the complete schema.
  20261202_runtime_backend_role.sql
)

for migration in "${migrations[@]}"; do
  file="$repo_root/migrations/$migration"
  if [[ ! -s "$file" ]]; then
    echo "Missing migration file: $file" >&2
    exit 1
  fi
  echo "Applying $migration"
  docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
    sh -ec 'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' < "$file"
done

result="$(docker compose --env-file "$env_file" -f "$compose_file" exec -T postgres \
  sh -ec 'psql -X -v ON_ERROR_STOP=1 -A -t -U "$POSTGRES_USER" -d "$POSTGRES_DB"' <<'SQL'
SELECT
  to_regclass('testagram_local.polls') IS NOT NULL
  AND to_regclass('testagram_local.conversations') IS NOT NULL
  AND (SELECT count(*) FROM pg_policies WHERE schemaname='testagram_local' AND policyname IN ('polls_backend_service_access','poll_options_backend_service_access','poll_votes_backend_service_access','thread_reposts_backend_service_access','thread_likes_backend_service_access','thread_bookmarks_backend_service_access')) = 6
  AND (SELECT count(*) FROM pg_policies WHERE schemaname='testagram_local' AND policyname IN ('social_lists_backend_service_access','social_list_members_backend_service_access','social_list_posts_backend_service_access','post_drafts_backend_service_access','scheduled_posts_backend_service_access','stories_backend_service_access','story_views_backend_service_access','story_reactions_backend_service_access','social_reports_backend_service_access','social_moderation_actions_backend_service_access','social_moderation_appeals_backend_service_access','social_safety_events_backend_service_access')) = 12
  AND (SELECT count(*) FROM pg_policies WHERE schemaname='testagram_local' AND policyname IN ('conversations_backend_service_access','conversation_members_backend_service_access','messages_backend_service_access','message_reactions_backend_service_access','message_stars_backend_service_access','call_sessions_backend_service_access','call_participants_backend_service_access','communication_outbox_backend_service_access','wallets_backend_service_access','wallet_transfers_backend_service_access','wallet_ledger_entries_backend_service_access','wallet_transactions_backend_service_access','wallet_topups_backend_service_access','audio_spaces_backend_service_access','audio_space_participants_backend_service_access','audio_space_speaker_requests_backend_service_access','audio_space_superchats_backend_service_access','notification_events_backend_service_access','notification_deliveries_backend_service_access','push_devices_backend_service_access','notification_preferences_backend_service_access','notification_reaction_aggregates_backend_service_access','notification_push_attempts_backend_service_access')) = 23
  AND (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='testagram_local' AND c.relname IN ('conversations','conversation_members','messages','message_reactions','message_stars','call_sessions','call_participants','communication_outbox','wallets','wallet_transfers','wallet_ledger_entries','wallet_transactions','wallet_topups','audio_spaces','audio_space_participants','audio_space_speaker_requests','audio_space_superchats','notification_events','notification_deliveries','push_devices','notification_preferences','notification_reaction_aggregates','notification_push_attempts') AND c.relrowsecurity) = 23
  AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='testagram_local' AND table_name='communication_outbox' AND column_name='lease_token')
  AND EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname='testagram_local' AND indexname='testagram_local_communication_outbox_reclaim_idx')
  AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='testagram_local.wallet_transfers'::regclass AND tgname='wallet_transfers_ledger_pair_check' AND NOT tgisinternal)
  AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='testagram_local.wallet_ledger_entries'::regclass AND tgname='wallet_ledger_entries_pair_check' AND NOT tgisinternal)
  AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='testagram_local.wallet_transfers'::regclass AND tgname='wallet_transfers_immutable' AND NOT tgisinternal)
  AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='testagram_local.wallet_ledger_entries'::regclass AND tgname='wallet_ledger_entries_immutable' AND NOT tgisinternal)
  AND (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='testagram_local' AND c.relname IN ('social_lists','social_list_members','social_list_posts','post_drafts','scheduled_posts','stories','story_views','story_reactions','social_reports','social_moderation_actions','social_moderation_appeals','social_safety_events') AND c.relrowsecurity) = 12
  AND EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname='testagram_local' AND indexname='social_stories_author_client_id_uidx')
  AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='testagram_local' AND table_name='stories' AND column_name='client_story_id')
  AND EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app' AND rolcanlogin AND NOT rolsuper AND NOT rolbypassrls AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolinherit)
  AND NOT EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles r ON r.oid=m.member WHERE r.rolname='testagram_app')
  AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_roles r ON r.oid=c.relowner WHERE r.rolname='testagram_app' AND c.relkind IN ('r','p','v','m','S','f'))
  AND NOT EXISTS (
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE c.relkind IN ('r','p') AND c.relrowsecurity
      AND n.nspname NOT IN ('pg_catalog','information_schema')
      AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%'
      AND NOT EXISTS (SELECT 1 FROM pg_policies p WHERE p.schemaname=n.nspname AND p.tablename=c.relname AND p.roles @> ARRAY['testagram_app']::name[])
  )
  AND NOT EXISTS (
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE c.relkind IN ('r','p','v','m','f')
      AND n.nspname NOT IN ('pg_catalog','information_schema')
      AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%'
      AND NOT has_table_privilege('testagram_app',c.oid,'SELECT')
  )
  AND NOT EXISTS (
    SELECT 1 FROM pg_namespace n
    WHERE n.nspname NOT IN ('pg_catalog','information_schema')
      AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%'
      AND NOT has_schema_privilege('testagram_app',n.oid,'USAGE')
  )
  AND NOT EXISTS (
    SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
    WHERE c.relkind IN ('r','p','v','m','f')
      AND n.nspname NOT IN ('pg_catalog','information_schema')
      AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%'
      AND (CASE WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname='anon') THEN has_table_privilege('anon',c.oid,'SELECT') ELSE false END OR CASE WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname='authenticated') THEN has_table_privilege('authenticated',c.oid,'SELECT') ELSE false END)
  )
  AND to_regclass('testagram_local.messages') IS NOT NULL
  AND to_regclass('testagram_local.call_sessions') IS NOT NULL
  AND to_regclass('testagram_local.communication_outbox') IS NOT NULL
  AND to_regclass('testagram_local.notification_events') IS NOT NULL
  AND to_regclass('testagram_local.notification_deliveries') IS NOT NULL
  AND to_regclass('testagram_local.push_devices') IS NOT NULL
  AND to_regclass('testagram_local.notification_preferences') IS NOT NULL
  AND to_regclass('testagram_local.notification_push_attempts') IS NOT NULL
  AND to_regclass('testagram_tv.channel_catalog') IS NOT NULL
  AND to_regprocedure('testagram_media.demote_asset_on_replica_degradation()') IS NOT NULL
  AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgname='media_replica_degradation_demotes_asset' AND NOT tgisinternal)
  AND to_regclass('testagram_local.wallets') IS NOT NULL
  AND to_regclass('testagram_local.wallet_transfers') IS NOT NULL
  AND to_regclass('testagram_local.wallet_ledger_entries') IS NOT NULL
  AND to_regclass('testagram_local.wallet_transactions') IS NOT NULL
  AND to_regclass('testagram_local.wallet_topups') IS NOT NULL
  AND EXISTS (SELECT 1 FROM pg_constraint WHERE conname='wallet_transactions_transfer_or_topup_check')
  AND EXISTS (SELECT 1 FROM pg_constraint WHERE conname='wallet_ledger_transfer_or_topup_check')
  AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='testagram_local' AND table_name='messages' AND column_name='e2ee_enabled' AND column_default='false')
  AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='testagram_local' AND table_name='call_sessions' AND column_name='e2ee_enabled' AND column_default='false');
SQL
)"
if [[ "$result" != "t" ]]; then
  echo "Runtime migration verification failed; inspect PostgreSQL schema and logs. Backup retained at $backup." >&2
  exit 1
fi

echo "PASS: messaging, notifications, polls, TV catalog, media recovery and wallet schemas verified."
echo "No provider payout, live M-Pesa settlement, TURN relay or media-provider acceptance is implied by schema application.";
