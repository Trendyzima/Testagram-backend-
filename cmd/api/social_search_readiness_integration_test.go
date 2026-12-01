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
