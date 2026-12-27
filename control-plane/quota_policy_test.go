package main

import (
	"testing"
	"time"
)

func testQuotaEvidence(now time.Time) QuotaEvidence {
	return QuotaEvidence{
		Resource: "workers.requests", Window: QuotaWindowDaily,
		Used: 70, Limit: 100, ObservedAt: now.Add(-time.Minute),
		WindowStart: now.Truncate(24*time.Hour), ResetAt: now.Truncate(24*time.Hour).Add(24*time.Hour),
		Source: "test-fixture", Exact: true, AuthoritativeForLimit: true,
	}
}

func testQuotaPolicy() QuotaPolicy {
	return QuotaPolicy{WarningFraction: .80, CriticalFraction: .95, MaxSampleAge: 10*time.Minute}
}

func TestAssessQuotaResourceScopedThresholds(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p := testQuotaPolicy()
	e := testQuotaEvidence(now)
	if got := AssessQuota(e, now, p).State; got != QuotaPrimary { t.Fatalf("state=%s", got) }
	e.Used = 82
	if got := AssessQuota(e, now, p).State; got != QuotaDegraded { t.Fatalf("warning state=%s", got) }
	e.Used = 100
	if got := AssessQuota(e, now, p).State; got != QuotaTakeover { t.Fatalf("hard limit state=%s", got) }
}

func TestEstimatedOrStaleUsageCannotProveHardExhaustion(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p := testQuotaPolicy()
	e := testQuotaEvidence(now)
	e.Used, e.Exact = 1000, false
	if got := AssessQuota(e, now, p).State; got != QuotaDegraded { t.Fatalf("estimated hard limit must only degrade, got %s", got) }
	e.Exact = true
	e.ObservedAt = now.Add(-11*time.Minute)
	if got := AssessQuota(e, now, p).State; got != QuotaUnknown { t.Fatalf("stale usage must be unknown, got %s", got) }
}

func TestHardLimitSignalIsResourceSpecificAndImmediate(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	e := testQuotaEvidence(now)
	e.HardLimitSignal = true
	e.ObservedAt = now.Add(-time.Minute)
	if got := AssessQuota(e, now, testQuotaPolicy()).State; got != QuotaTakeover { t.Fatalf("classified hard-limit response should trigger scoped takeover, got %s", got) }
	e.Resource = ""
	if got := AssessQuota(e, now, testQuotaPolicy()).State; got != QuotaUnknown { t.Fatalf("unscoped signal must not trigger takeover, got %s", got) }
	e.Resource = "workers.requests"
	e.ObservedAt = now.Add(-11 * time.Minute)
	if got := AssessQuota(e, now, testQuotaPolicy()).State; got != QuotaUnknown { t.Fatalf("stale hard-limit signal must not trigger takeover, got %s", got) }
}

func TestDailyAndMonthlyWindowsAreExplicit(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	e := testQuotaEvidence(now)
	e.Window = QuotaWindowMonthly
	e.WindowStart = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	e.ResetAt = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := AssessQuota(e, now, testQuotaPolicy()).State; got != QuotaPrimary { t.Fatalf("monthly state=%s", got) }
	e.Window = "unknown"
	if got := AssessQuota(e, now, testQuotaPolicy()).State; got != QuotaUnknown { t.Fatalf("unknown window state=%s", got) }
}

func TestFailbackRequiresWindowRefreshProbesAndReconciliation(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 5, 0, 0, time.UTC)
	previous := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	e := testQuotaEvidence(now)
	e.Used = 10
	e.WindowStart = now.Truncate(24*time.Hour)
	e.ResetAt = e.WindowStart.Add(24*time.Hour)
	e.ObservedAt = now.Add(-time.Minute)
	if CanFailback(e, previous, now, 3, true, testQuotaPolicy()) != true { t.Fatal("expected failback after verified reset, probes and reconciliation") }
	if CanFailback(e, previous, now, 2, true, testQuotaPolicy()) { t.Fatal("must require three healthy probes") }
	if CanFailback(e, previous, now, 3, false, testQuotaPolicy()) { t.Fatal("must require reconciliation") }
	if CanFailback(e, e.WindowStart, now, 3, true, testQuotaPolicy()) { t.Fatal("same window must not fail back") }
	e.Exact = false
	if CanFailback(e, previous, now, 3, true, testQuotaPolicy()) { t.Fatal("estimated usage must not authorize failback") }
}

func TestQuotaPolicyRejectsInvalidThresholds(t *testing.T) {
	if testQuotaPolicy().Validate() != nil { t.Fatal("valid policy rejected") }
	bad := testQuotaPolicy()
	bad.CriticalFraction = .5
	if bad.Validate() == nil { t.Fatal("invalid thresholds accepted") }
}

func TestExactButNonAuthoritativeAnalyticsCannotTriggerHardTakeover(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	e := testQuotaEvidence(now)
	e.Used = 100
	e.AuthoritativeForLimit = false
	if got := AssessQuota(e, now, testQuotaPolicy()).State; got != QuotaDegraded {
		t.Fatalf("non-authoritative exact analytics must only degrade, got %s", got)
	}
}
