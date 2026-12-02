package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSocialSearchSchemaReadinessPostgresIntegration(t *testing.T) {
	databaseURL := os.Getenv("TESTAGRAM_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TESTAGRAM_TEST_DATABASE_URL is not configured")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to PostgreSQL integration database: %v", err)
	}
	defer conn.Close(context.Background())

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin readiness fixture transaction: %v", err)
	}
	defer tx.Rollback(context.Background())

	ready, err := socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check complete social-search schema: %v", err)
	}
	if !ready {
		t.Fatal("complete social-search and media schema with SELECT privileges must report ready")
	}

	// Exercise the exact production posts-search statement, including anonymous
	// visibility filtering and non-array JSON media metadata.
	publicAuthor := "00000000-0000-4000-8000-000000000001"
	protectedAuthor := "00000000-0000-4000-8000-000000000002"
	publicPost := "00000000-0000-4000-8000-000000000011"
	protectedPost := "00000000-0000-4000-8000-000000000012"
	if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.accounts
		(user_id,username,display_name,avatar_key,protected_account,account_status,discoverable_by_username)
		VALUES ($1::uuid,'public-author','Public Author','',false,'active',true),
		       ($2::uuid,'protected-author','Protected Author','',true,'active',true)`,
		publicAuthor, protectedAuthor); err != nil {
		t.Fatalf("seed post-search account fixtures: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.posts
		(id,author_id,text,visibility,media_ids,language,created_at,deleted_at,likes_count,replies_count,reposts_count)
		VALUES ($1::uuid,$2::uuid,'search fixture public post','public','{}'::jsonb,'en',now(),NULL,0,0,0),
		       ($3::uuid,$4::uuid,'search fixture protected post','public','[]'::jsonb,'en',now(),NULL,0,0,0)`,
		publicPost, publicAuthor, protectedPost, protectedAuthor); err != nil {
		t.Fatalf("seed post-search post fixtures: %v", err)
	}
	rows, err := tx.Query(ctx, advancedSearchPostsSQL("p.created_at DESC,p.id DESC"), nil, "search fixture", 20, false, nil, nil, nil, nil, false)
	if err != nil {
		t.Fatalf("execute production anonymous posts-search SQL: %v", err)
	}
	visible := map[string]bool{}
	for rows.Next() {
		var id, authorID, body, visibility, language string
		var media []byte
		var createdAt time.Time
		var likes, replies, reposts int64
		var username, displayName, avatar string
		var protected, following bool
		if err := rows.Scan(&id, &authorID, &body, &visibility, &media, &language, &createdAt,
			&likes, &replies, &reposts, &username, &displayName, &avatar, &protected, &following); err != nil {
			rows.Close()
			t.Fatalf("scan production posts-search fixture: %v", err)
		}
		if following {
			rows.Close()
			t.Fatal("anonymous search must never return is_following=true")
		}
		visible[id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate production posts-search fixture: %v", err)
	}
	rows.Close()
	if !visible[publicPost] || visible[protectedPost] {
		t.Fatalf("anonymous search visibility mismatch: public=%t protected=%t", visible[publicPost], visible[protectedPost])
	}
	mediaRows, err := tx.Query(ctx, advancedSearchPostsSQL("p.created_at DESC,p.id DESC"), nil, "search fixture", 20, true, nil, nil, nil, nil, false)
	if err != nil {
		t.Fatalf("media-only search must safely handle non-array media JSON: %v", err)
	}
	if mediaRows.Next() {
		mediaRows.Close()
		t.Fatal("non-array media metadata must not match media-only search")
	}
	if err := mediaRows.Err(); err != nil {
		mediaRows.Close()
		t.Fatalf("iterate media-only search fixture: %v", err)
	}
	mediaRows.Close()

	// Execute the exact production video-only predicate against the PostgreSQL
	// fixture. The media owner is TEXT while the post author is UUID.
	predicate := strings.ReplaceAll(advancedSearchVideoOnlyPredicate, "$9", "$1")
	predicateSQL := "SELECT " + predicate + " FROM (SELECT gen_random_uuid() AS author_id, '[]'::jsonb AS media_ids) p"
	var predicateResult bool
	if err := tx.QueryRow(ctx, predicateSQL, false).Scan(&predicateResult); err != nil {
		t.Fatalf("execute production video-only search predicate: %v", err)
	}
	if !predicateResult {
		t.Fatal("video-only predicate must be true when video_only is disabled")
	}
	malformedVideoSQL := "SELECT " + strings.ReplaceAll(advancedSearchVideoOnlyPredicate, "$9", "$1") +
		" FROM (SELECT gen_random_uuid() AS author_id, '{}'::jsonb AS media_ids) p"
	if err := tx.QueryRow(ctx, malformedVideoSQL, true).Scan(&predicateResult); err != nil {
		t.Fatalf("video-only predicate must safely handle non-array legacy media JSON: %v", err)
	}
	if predicateResult {
		t.Fatal("non-array media metadata must not match video-only search")
	}

	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_media.assets ALTER COLUMN owner_id TYPE uuid USING NULL::uuid`); err != nil {
		t.Fatalf("temporarily change media owner_id to UUID: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness with a mismatched media owner ID type: %v", err)
	}
	if ready {
		t.Fatal("readiness must fail when media owner_id violates the TEXT contract")
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_media.assets ALTER COLUMN owner_id TYPE text USING owner_id::text`); err != nil {
		t.Fatalf("restore media owner_id TEXT type: %v", err)
	}

	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_media.assets RENAME COLUMN checksum_sha256 TO checksum_readiness_probe`); err != nil {
		t.Fatalf("temporarily remove a required media checksum column: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness with a missing media column: %v", err)
	}
	if ready {
		t.Fatal("readiness must fail when a required media metadata column is missing")
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_media.assets RENAME COLUMN checksum_readiness_probe TO checksum_sha256`); err != nil {
		t.Fatalf("restore required media checksum column: %v", err)
	}

	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_local.posts RENAME COLUMN media_ids TO media_ids_readiness_probe`); err != nil {
		t.Fatalf("temporarily remove a required search column: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness with a missing search column: %v", err)
	}
	if ready {
		t.Fatal("readiness must fail when a required post-search column is missing")
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_local.posts RENAME COLUMN media_ids_readiness_probe TO media_ids`); err != nil {
		t.Fatalf("restore required search column: %v", err)
	}

	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_local.mutes RENAME TO mutes_readiness_probe`); err != nil {
		t.Fatalf("temporarily remove a required search relation: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness with a missing search relation: %v", err)
	}
	if ready {
		t.Fatal("readiness must fail when a required post-search relation is missing")
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_local.mutes_readiness_probe RENAME TO mutes`); err != nil {
		t.Fatalf("restore required search relation: %v", err)
	}

	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_media.storage_replicas RENAME TO storage_replicas_readiness_probe`); err != nil {
		t.Fatalf("temporarily remove a required media replica relation: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness with a missing media replica relation: %v", err)
	}
	if ready {
		t.Fatal("readiness must fail when the media replica relation is missing")
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE testagram_media.storage_replicas_readiness_probe RENAME TO storage_replicas`); err != nil {
		t.Fatalf("restore required media replica relation: %v", err)
	}

	if _, err := tx.Exec(ctx, `CREATE ROLE testagram_search_readiness_probe NOLOGIN`); err != nil {
		t.Fatalf("create isolated least-privilege probe role: %v", err)
	}
	if _, err := tx.Exec(ctx, `GRANT USAGE ON SCHEMA testagram_local, testagram_media TO testagram_search_readiness_probe`); err != nil {
		t.Fatalf("grant probe schema usage: %v", err)
	}
	if _, err := tx.Exec(ctx, `GRANT SELECT ON testagram_local.accounts, testagram_local.posts, testagram_local.follows, testagram_local.blocks, testagram_local.mutes, testagram_media.assets, testagram_media.storage_replicas TO testagram_search_readiness_probe`); err != nil {
		t.Fatalf("grant probe search reads: %v", err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE testagram_search_readiness_probe`); err != nil {
		t.Fatalf("assume complete probe role: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness for complete least-privilege role: %v", err)
	}
	if !ready {
		t.Fatal("least-privilege role with the required reads must report ready")
	}
	if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
		t.Fatalf("reset probe role: %v", err)
	}
	if _, err := tx.Exec(ctx, `REVOKE SELECT ON testagram_media.storage_replicas FROM testagram_search_readiness_probe`); err != nil {
		t.Fatalf("remove one required search read privilege: %v", err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE testagram_search_readiness_probe`); err != nil {
		t.Fatalf("re-assume restricted probe role: %v", err)
	}
	ready, err = socialSearchSchemaReady(ctx, tx)
	if err != nil {
		t.Fatalf("check readiness for restricted role: %v", err)
	}
	if ready {
		t.Fatal("readiness must fail when the application role lacks a required SELECT privilege")
	}
	if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
		t.Fatalf("reset restricted probe role: %v", err)
	}
}
