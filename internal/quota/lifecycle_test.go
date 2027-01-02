package quota

import (
	"path/filepath"
	"testing"
	"time"
)

func lifecycleFixture(t *testing.T) (*LifecycleController, time.Time) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	store := &QuotaStateStore{Path: filepath.Join(t.TempDir(), "continuity", "quota-state.json")}
	return &LifecycleController{Store: store, Policy: QuotaPolicy{WarningFraction: .70, CriticalFraction: .90, MaxSampleAge: 20*time.Minute}}, now
}

func TestLifecycleTakeoverIsResourceSpecific(t *testing.T) {
	controller, now := lifecycleFixture(t)
	if err := controller.Activate("d1.rows_read", QuotaWindowDaily, "worker.error_classifier", now); err != nil { t.Fatal(err) }
	doc, err := controller.Store.Load()
	if err != nil { t.Fatal(err) }
	if got := doc.Assessments["d1.rows_read/daily"].State; got != QuotaTakeover { t.Fatalf("read state=%s", got) }
	if got := doc.Assessments["d1.rows_written/daily"].State; got != "" { t.Fatalf("write resource changed unexpectedly: %s", got) }
	if err := controller.Activate("workers.requests", QuotaWindowDaily, "worker.error_classifier", now); err == nil { t.Fatal("non-D1 resource must not enter D1 continuity controller") }
}

func TestLifecycleRejectsStaleOrUnscopedHardLimit(t *testing.T) {
	controller, now := lifecycleFixture(t)
	if err := controller.Activate("d1.rows_written", QuotaWindowDaily, "", now); err == nil { t.Fatal("empty evidence source accepted") }
	if err := controller.Activate("d1.rows_written", QuotaWindowMonthly, "worker.error_classifier", now); err == nil { t.Fatal("monthly D1 row quota accepted") }
	if err := controller.Activate("d1.rows_written", QuotaWindowDaily, "worker.error_classifier", now.Add(-time.Hour)); err == nil { t.Fatal("stale hard-limit signal accepted") }
}

func TestLifecycleRestoreRequiresAuthoritativeNewWindowProbesAndReplay(t *testing.T) {
	controller, now := lifecycleFixture(t)
	if err := controller.Activate("d1.rows_written", QuotaWindowDaily, "worker.error_classifier", now); err != nil { t.Fatal(err) }
	recoveryNow := now.Add(24*time.Hour + 5*time.Minute)
	previousWindow := now.Truncate(24*time.Hour)
	newWindow := previousWindow.Add(24*time.Hour)
	evidence := QuotaEvidence{
		Resource: "d1.rows_written", Window: QuotaWindowDaily, Used: 10, Limit: 100,
		ObservedAt: recoveryNow.Add(-time.Minute), WindowStart: newWindow, ResetAt: newWindow.Add(24*time.Hour),
		Source: "verified-primary-probe", Exact: true, AuthoritativeForLimit: true,
	}
	if restored, err := controller.Restore("d1.rows_written", evidence, previousWindow, recoveryNow, 3, false); err != nil || restored { t.Fatalf("replay-incomplete recovery accepted: restored=%v err=%v", restored, err) }
	if restored, err := controller.Restore("d1.rows_written", evidence, previousWindow, recoveryNow, 2, true); err != nil || restored { t.Fatalf("insufficient probes accepted: restored=%v err=%v", restored, err) }
	estimated := evidence
	estimated.AuthoritativeForLimit = false
	if restored, err := controller.Restore("d1.rows_written", estimated, previousWindow, recoveryNow, 3, true); err != nil || restored { t.Fatalf("non-authoritative evidence accepted: restored=%v err=%v", restored, err) }
	restored, err := controller.Restore("d1.rows_written", evidence, previousWindow, recoveryNow, 3, true)
	if err != nil || !restored { t.Fatalf("verified recovery rejected: restored=%v err=%v", restored, err) }
	doc, err := controller.Store.Load()
	if err != nil { t.Fatal(err) }
	if got := doc.Assessments["d1.rows_written/daily"].State; got != QuotaPrimary { t.Fatalf("restored state=%s", got) }
	if got := doc.Assessments["d1.rows_read/daily"].State; got != "" { t.Fatalf("unrelated read resource changed: %s", got) }
}


func TestLifecycleProbeFailbackRequiresNewUTCWindowThreeProbesAndCompletedReplay(t *testing.T) {
	controller, now := lifecycleFixture(t)
	oldWindow := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if err := controller.Activate("d1.rows_read", QuotaWindowDaily, "worker.error_classifier", now); err != nil { t.Fatal(err) }
	if restored, err := controller.RestoreAfterProbes("d1.rows_read", oldWindow, now, now, 3, true); err != nil || restored {
		t.Fatalf("same-window recovery accepted: restored=%v err=%v", restored, err)
	}
	recoveryNow := now.Add(24*time.Hour + 5*time.Minute)
	newWindow := time.Date(recoveryNow.Year(), recoveryNow.Month(), recoveryNow.Day(), 0, 0, 0, 0, time.UTC)
	if restored, err := controller.RestoreAfterProbes("d1.rows_read", newWindow, recoveryNow, recoveryNow, 2, true); err == nil || restored {
		t.Fatalf("insufficient probes accepted: restored=%v err=%v", restored, err)
	}
	if restored, err := controller.RestoreAfterProbes("d1.rows_read", newWindow, newWindow.Add(-time.Second), recoveryNow, 3, true); err == nil || restored {
		t.Fatalf("pre-reset probe evidence accepted: restored=%v err=%v", restored, err)
	}
	if restored, err := controller.RestoreAfterProbes("d1.rows_read", newWindow, recoveryNow, recoveryNow, 3, false); err == nil || restored {
		t.Fatalf("incomplete replay accepted: restored=%v err=%v", restored, err)
	}
	restored, err := controller.RestoreAfterProbes("d1.rows_read", newWindow, recoveryNow, recoveryNow, 3, true)
	if err != nil || !restored { t.Fatalf("verified probe failback rejected: restored=%v err=%v", restored, err) }
	doc, err := controller.Store.Load()
	if err != nil { t.Fatal(err) }
	if got := doc.Assessments["d1.rows_read/daily"].State; got != QuotaPrimary { t.Fatalf("restored state=%s", got) }
	if got := doc.Evidence["d1.rows_read/daily"].AuthoritativeForLimit; got { t.Fatal("availability probes must not be misrepresented as authoritative usage telemetry") }
}
