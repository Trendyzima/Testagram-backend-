package main

import (
	"strings"
	"testing"
)

func TestSocialIPRateLimitBucketHashIsKeyedAndCanonical(t *testing.T) {
	t.Setenv("TESTAGRAM_AUTH_JWT_SECRET", "unit-test-social-rate-limit-secret-with-at-least-32-bytes")

	first, err := socialIPRateLimitBucketHash("203.0.113.77")
	if err != nil {
		t.Fatal(err)
	}
	second, err := socialIPRateLimitBucketHash("203.0.113.77")
	if err != nil {
		t.Fatal(err)
	}
	other, err := socialIPRateLimitBucketHash("203.0.113.78")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("same canonical client IP did not produce a stable rate-limit bucket")
	}
	if first == other {
		t.Fatal("different client IPs shared a rate-limit bucket")
	}
	if len(first) != 64 || strings.Contains(first, "203.0.113.77") {
		t.Fatalf("rate-limit bucket is not an opaque 32-byte digest: %q", first)
	}
}

func TestSocialIPRateLimitBucketHashFailsClosedWithoutKeyOrValidIP(t *testing.T) {
	t.Setenv("TESTAGRAM_AUTH_JWT_SECRET", "")
	if _, err := socialIPRateLimitBucketHash("203.0.113.77"); err == nil {
		t.Fatal("missing native authentication key must fail closed")
	}
	t.Setenv("TESTAGRAM_AUTH_JWT_SECRET", "unit-test-social-rate-limit-secret-with-at-least-32-bytes")
	if _, err := socialIPRateLimitBucketHash("not-an-ip"); err == nil {
		t.Fatal("invalid client IP must fail closed")
	}
}
