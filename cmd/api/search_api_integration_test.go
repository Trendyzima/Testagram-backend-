package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestSearchAPIPostsQueryPostgresIntegration executes the exact SQL used by
// GET /api/search?kind=posts against the CI PostgreSQL schema. The readiness
// test validates relations and privileges; this test catches query/schema drift
// and verifies anonymous, follower, block, mute and media-only filtering.
func TestSearchAPIPostsQueryPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("TESTAGRAM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TESTAGRAM_TEST_DATABASE_URL is not configured")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to PostgreSQL integration database: %v", err)
	}
	defer conn.Close(context.Background())

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin posts-search fixture transaction: %v", err)
	}
	defer tx.Rollback(context.Background())

	suffix := time.Now().UnixNano() % 0xffffffffffff
	suffixText := fmt.Sprintf("%012x", suffix)
	publicAuthor := fmt.Sprintf("00000000-0000-4000-8000-%012x", suffix)
	protectedAuthor := fmt.Sprintf("10000000-0000-4000-8000-%012x", suffix)
	viewerID := fmt.Sprintf("20000000-0000-4000-8000-%012x", suffix)
	publicPost := fmt.Sprintf("30000000-0000-4000-8000-%012x", suffix)
	mediaPost := fmt.Sprintf("40000000-0000-4000-8000-%012x", suffix)
	protectedPost := fmt.Sprintf("50000000-0000-4000-8000-%012x", suffix)

	if _, err := tx.Exec(ctx, `
INSERT INTO testagram_local.accounts
  (user_id,username,display_name,avatar_key,protected_account,account_status,discoverable_by_username)
VALUES
  ($1::uuid,'searchpublic' || $4,'Public Search Author','',false,'active',true),
  ($2::uuid,'searchprotected' || $4,'Protected Search Author','',true,'active',true),
  ($3::uuid,'searchviewer' || $4,'Search Viewer','',false,'active',true)`, publicAuthor, protectedAuthor, viewerID, suffixText); err != nil {
		t.Fatalf("seed posts-search account fixtures: %v", err)
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO testagram_local.posts
  (id,author_id,text,visibility,media_ids,language,created_at,deleted_at,likes_count,replies_count,reposts_count)
VALUES
  ($1::uuid,$4::uuid,'search fixture public post','public','[]'::jsonb,'en',now(),NULL,0,0,0),
  ($2::uuid,$4::uuid,'search fixture media post','public','["users/search/0123456789abcdef0123456789abcdef"]'::jsonb,'en',now(),NULL,0,0,0),
  ($3::uuid,$5::uuid,'search fixture protected post','followers','[]'::jsonb,'en',now(),NULL,0,0,0)`,
		publicPost, mediaPost, protectedPost, publicAuthor, protectedAuthor); err != nil {
		t.Fatalf("seed posts-search post fixtures: %v", err)
	}

	queryIDs := func(viewer any, mediaOnly bool) map[string]bool {
		t.Helper()
		rows, queryErr := tx.Query(ctx, "SELECT id FROM ("+socialSearchPostsSQL+") AS search_results", viewer, "search fixture", 20, mediaOnly)
		if queryErr != nil {
			t.Fatalf("execute production posts-search SQL: %v", queryErr)
		}
		defer rows.Close()
		ids := make(map[string]bool)
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				t.Fatalf("scan production posts-search result: %v", scanErr)
			}
			ids[id] = true
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			t.Fatalf("iterate production posts-search results: %v", rowsErr)
		}
		return ids
	}

	anonymous := queryIDs(nil, false)
	if !anonymous[publicPost] || anonymous[protectedPost] || anonymous[mediaPost] != true {
		t.Fatalf("anonymous visibility mismatch: public=%t media=%t protected=%t", anonymous[publicPost], anonymous[mediaPost], anonymous[protectedPost])
	}

	if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.follows(follower_id,following_id,status)
VALUES($1::uuid,$2::uuid,'accepted')`, viewerID, protectedAuthor); err != nil {
		t.Fatalf("seed accepted follow: %v", err)
	}
	following := queryIDs(viewerID, false)
	if !following[protectedPost] || !following[publicPost] {
		t.Fatalf("accepted follower should see public and followed-author posts: public=%t protected=%t", following[publicPost], following[protectedPost])
	}

	if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.blocks(blocker_id,blocked_id)
VALUES($1::uuid,$2::uuid)`, viewerID, publicAuthor); err != nil {
		t.Fatalf("seed block relationship: %v", err)
	}
	blocked := queryIDs(viewerID, false)
	if blocked[publicPost] || blocked[mediaPost] {
		t.Fatalf("blocked author's posts must be excluded: public=%t media=%t", blocked[publicPost], blocked[mediaPost])
	}

	if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.mutes(muter_id,muted_id)
VALUES($1::uuid,$2::uuid)`, viewerID, protectedAuthor); err != nil {
		t.Fatalf("seed mute relationship: %v", err)
	}
	muted := queryIDs(viewerID, false)
	if muted[protectedPost] {
		t.Fatal("muted author's posts must be excluded")
	}

	mediaOnly := queryIDs(nil, true)
	if !mediaOnly[mediaPost] || mediaOnly[publicPost] || mediaOnly[protectedPost] {
		t.Fatalf("media-only search mismatch: media=%t public=%t protected=%t", mediaOnly[mediaPost], mediaOnly[publicPost], mediaOnly[protectedPost])
	}
}
