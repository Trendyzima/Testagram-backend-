package quota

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

func TestClassifyCloudflareQuotaFailuresPrecisely(t *testing.T) {
	worker := ClassifyCloudflareQuotaFailure(1027,"")
	if !worker.HardLimit || worker.Resource != "workers.requests" || worker.Window != QuotaWindowDaily { t.Fatalf("unexpected 1027 classification: %#v",worker) }
	spend := ClassifyCloudflareQuotaFailure(1103,"")
	if spend.HardLimit || !spend.RequiresSpendLimitCheck || spend.Window != QuotaWindowMonthly { t.Fatalf("1103 must require spending-limit confirmation: %#v",spend) }
	d1Read := ClassifyCloudflareQuotaFailure(0,"Your account has exceeded D1's free tier daily row read limit. Upgrade to a paid plan or wait until tomorrow (midnight UTC) to continue.")
	if !d1Read.HardLimit || d1Read.Resource != "d1.rows_read" { t.Fatalf("unexpected D1 read classification: %#v",d1Read) }
	d1Write := ClassifyCloudflareQuotaFailure(0,"Your account has exceeded D1's free tier daily row write limit. Upgrade to a paid plan or wait until tomorrow (midnight UTC) to continue.")
	if !d1Write.HardLimit || d1Write.Resource != "d1.rows_written" { t.Fatalf("unexpected D1 write classification: %#v",d1Write) }
	wrappedRead := ClassifyCloudflareQuotaFailure(0,"D1_ERROR: Your account has exceeded D1's free tier daily row read limit. Upgrade to a paid plan or wait until tomorrow (midnight UTC) to continue.")
	if !wrappedRead.HardLimit || wrappedRead.Resource != "d1.rows_read" { t.Fatalf("wrapped D1 read error was not classified: %#v",wrappedRead) }
	wrappedWrite := ClassifyCloudflareQuotaFailure(0,"D1_ERROR: Your account has exceeded D1's free tier daily row write limit. Upgrade to a paid plan or wait until tomorrow (midnight UTC) to continue.")
	if !wrappedWrite.HardLimit || wrappedWrite.Resource != "d1.rows_written" { t.Fatalf("wrapped D1 write error was not classified: %#v",wrappedWrite) }
	for _, message := range []string{"D1_ERROR: database is busy","D1_ERROR: no such table: users","D1_ERROR: Your account has exceeded D1's free tier daily row write limit due to an unrelated wrapper"} {
		got := ClassifyCloudflareQuotaFailure(0,message)
		if got.HardLimit { t.Fatalf("unrelated D1 error was misclassified: %#v",got) }
	}
	for _, code := range []int{1101,1102,1105,0} {
		got := ClassifyCloudflareQuotaFailure(code,"database is temporarily unavailable")
		if got.HardLimit || got.RequiresSpendLimitCheck { t.Fatalf("non-quota error %d misclassified: %#v",code,got) }
	}
}
