package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type socialSearchReadinessQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

const socialSearchReadinessSQL = `
WITH required_relations(name) AS (
	VALUES
		('testagram_local.accounts'),
		('testagram_local.posts'),
		('testagram_local.follows'),
		('testagram_local.blocks'),
		('testagram_local.mutes'),
		('testagram_media.assets'),
		('testagram_media.storage_replicas')
),
required_columns(table_name, column_name) AS (
	VALUES
		('testagram_local.accounts','user_id'),
		('testagram_local.accounts','username'),
		('testagram_local.accounts','display_name'),
		('testagram_local.accounts','avatar_key'),
		('testagram_local.accounts','protected_account'),
		('testagram_local.accounts','account_status'),
		('testagram_local.accounts','discoverable_by_username'),
		('testagram_local.posts','id'),
		('testagram_local.posts','author_id'),
		('testagram_local.posts','text'),
		('testagram_local.posts','visibility'),
		('testagram_local.posts','media_ids'),
		('testagram_local.posts','language'),
		('testagram_local.posts','created_at'),
		('testagram_local.posts','deleted_at'),
		('testagram_local.posts','likes_count'),
		('testagram_local.posts','replies_count'),
		('testagram_local.posts','reposts_count'),
		('testagram_local.follows','follower_id'),
		('testagram_local.follows','following_id'),
		('testagram_local.follows','status'),
		('testagram_local.blocks','blocker_id'),
		('testagram_local.blocks','blocked_id'),
		('testagram_local.mutes','muter_id'),
		('testagram_local.mutes','muted_id'),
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
		('testagram_local.accounts','user_id','uuid'),
		('testagram_local.accounts','username','text'),
		('testagram_local.accounts','display_name','text'),
		('testagram_local.accounts','avatar_key','text'),
		('testagram_local.accounts','protected_account','boolean'),
		('testagram_local.accounts','account_status','text'),
		('testagram_local.accounts','discoverable_by_username','boolean'),
		('testagram_local.posts','id','uuid'),
		('testagram_local.posts','author_id','uuid'),
		('testagram_local.posts','text','text'),
		('testagram_local.posts','visibility','text'),
		('testagram_local.posts','media_ids','jsonb'),
		('testagram_local.posts','language','text'),
		('testagram_local.posts','created_at','timestamp with time zone'),
		('testagram_local.posts','deleted_at','timestamp with time zone'),
		('testagram_local.posts','likes_count','bigint'),
		('testagram_local.posts','replies_count','bigint'),
		('testagram_local.posts','reposts_count','bigint'),
		('testagram_local.follows','follower_id','uuid'),
		('testagram_local.follows','following_id','uuid'),
		('testagram_local.follows','status','text'),
		('testagram_local.blocks','blocker_id','uuid'),
		('testagram_local.blocks','blocked_id','uuid'),
		('testagram_local.mutes','muter_id','uuid'),
		('testagram_local.mutes','muted_id','uuid'),
		('testagram_media.assets','object_key','text'),
		('testagram_media.assets','owner_id','text'),
		('testagram_media.assets','visibility','text'),
		('testagram_media.assets','content_type','text'),
		('testagram_media.assets','storage_namespace','text'),
		('testagram_media.assets','storage_provider','text'),
		('testagram_media.assets','status','text'),
		('testagram_media.assets','checksum_sha256','text'),
		('testagram_media.storage_replicas','object_key','text'),
		('testagram_media.storage_replicas','provider','text'),
		('testagram_media.storage_replicas','state','text')
)
SELECT
	NOT EXISTS (
		SELECT 1 FROM required_relations
		WHERE to_regclass(name) IS NULL
	)
	AND NOT EXISTS (
		SELECT 1
		FROM required_columns c
		WHERE NOT EXISTS (
			SELECT 1
			FROM pg_attribute a
			WHERE a.attrelid = to_regclass(c.table_name)
			  AND a.attname = c.column_name
			  AND a.attnum > 0
			  AND NOT a.attisdropped
		)
	)
	AND NOT EXISTS (
		SELECT 1
		FROM required_types t
		WHERE NOT EXISTS (
			SELECT 1
			FROM pg_attribute a
			WHERE a.attrelid=to_regclass(t.table_name)
			  AND a.attname=t.column_name
			  AND a.attnum>0
			  AND NOT a.attisdropped
			  AND format_type(a.atttypid,a.atttypmod)=t.formatted_type
		)
	)
	AND COALESCE(
		has_schema_privilege(current_user, to_regnamespace('testagram_local'), 'USAGE'),
		false
	)
	AND COALESCE(
		has_schema_privilege(current_user, to_regnamespace('testagram_media'), 'USAGE'),
		false
	)
	AND NOT EXISTS (
		SELECT 1
		FROM required_relations r
		WHERE NOT COALESCE(
			has_table_privilege(current_user, to_regclass(r.name), 'SELECT'),
			false
		)
	)
`

// socialSearchSchemaReady verifies the social graph and media metadata/replica
// relations, columns and read privileges used by posts search and media URL attachment. A live PostgreSQL ping alone is
// insufficient to establish that the application can execute that query.
func socialSearchSchemaReady(ctx context.Context, db socialSearchReadinessQueryer) (bool, error) {
	var ready bool
	if err := db.QueryRow(ctx, socialSearchReadinessSQL).Scan(&ready); err != nil {
		return false, err
	}
	return ready, nil
}
