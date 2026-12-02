package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSocialIPRateLimitPostgresIntegration(t *testing.T) {
	databaseURL := os.Getenv("TESTAGRAM_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TESTAGRAM_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to isolated PostgreSQL: %v", err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rate-limit integration transaction: %v", err)
	}
	defer tx.Rollback(context.Background())

	// This isolated test needs only the shared rate-limit contract. CREATE IF
	// NOT EXISTS lets it run against either a bare PostgreSQL service or the
	// fully migrated integration database without mutating committed schema.
	if _, err := tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS testagram_auth"); err != nil {
		t.Fatalf("create isolated authentication schema: %v", err)
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS testagram_auth.rate_limits (
		action TEXT NOT NULL,
		bucket_hash TEXT NOT NULL,
		window_start TIMESTAMPTZ NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 1,
		PRIMARY KEY(action,bucket_hash,window_start)
	)`); err != nil {
		t.Fatalf("create isolated PostgreSQL rate-limit contract: %v", err)
	}

	previousSecret := os.Getenv("TESTAGRAM_AUTH_JWT_SECRET")
	if err := os.Setenv("TESTAGRAM_AUTH_JWT_SECRET", "integration-only-social-rate-limit-secret-32-bytes"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if previousSecret == "" {
			_ = os.Unsetenv("TESTAGRAM_AUTH_JWT_SECRET")
		} else {
			_ = os.Setenv("TESTAGRAM_AUTH_JWT_SECRET", previousSecret)
		}
	}()

	// Use a deterministic, private documentation address with a changing final
	// octet so independent CI executions never share a committed rate bucket.
	stamp := uint64(time.Now().UTC().UnixNano())
	ip := fmt.Sprintf("2001:db8:%x:%x::1", (stamp>>16)&0xffff, stamp&0xffff)
	sharedIPHash, err := socialIPRateLimitBucketHash(ip)
	if err != nil {
		t.Fatalf("derive keyed social IP bucket: %v", err)
	}
	if len(sharedIPHash) != 64 {
		t.Fatalf("social IP bucket length=%d; want 64 hex characters", len(sharedIPHash))
	}

	for attempt := 1; attempt <= 3; attempt++ {
		allowed, err := socialRateLimitBucket(ctx, tx, "social-report-ip-ci", sharedIPHash, 2)
		if err != nil {
			t.Fatalf("increment shared cross-account network bucket: %v", err)
		}
		if allowed != (attempt <= 2) {
			t.Fatalf("same-IP account attempt %d allowed=%v; want %v", attempt, allowed, attempt <= 2)
		}
	}

	otherIP := "2001:db8::feed"
	otherIPHash, err := socialIPRateLimitBucketHash(otherIP)
	if err != nil {
		t.Fatalf("derive independent network bucket: %v", err)
	}
	if otherIPHash == sharedIPHash {
		t.Fatal("different IPs unexpectedly produced the same keyed bucket")
	}
	if allowed, err := socialRateLimitBucket(ctx, tx, "social-report-ip-ci", otherIPHash, 2); err != nil || !allowed {
		t.Fatalf("independent IP should have its own budget: allowed=%v err=%v", allowed, err)
	}
}
