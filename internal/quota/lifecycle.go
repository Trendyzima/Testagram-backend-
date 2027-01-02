package quota

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// LifecycleController persists independent D1 read/write continuity states.
// It stores aggregate evidence only; it never stores commands or user data.
type LifecycleController struct {
	Store  *QuotaStateStore
	Policy QuotaPolicy
	mu     sync.Mutex
}

func validD1Resource(resource string) bool {
	return resource == "d1.rows_read" || resource == "d1.rows_written"
}

// Activate records a fresh, explicitly classified D1 hard-limit event.
// It does not authorize fallback for any other resource or operation.
func (c *LifecycleController) Activate(resource string, window QuotaWindow, source string, observedAt time.Time) error {
	if c == nil || c.Store == nil || c.Policy.Validate() != nil {
		return errors.New("continuity lifecycle controller is not configured")
	}
	if !validD1Resource(resource) || window != QuotaWindowDaily || source == "" || observedAt.IsZero() {
		return errors.New("invalid resource-scoped D1 hard-limit evidence")
	}
	now := time.Now().UTC()
	if observedAt.After(now.Add(time.Minute)) || now.Sub(observedAt) > c.Policy.MaxSampleAge {
		return errors.New("D1 hard-limit evidence is stale or future-dated")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	doc, err := c.Store.Load()
	if err != nil { return err }
	key := resource + "/" + string(window)
	previous := doc.Assessments[key]
	if previous.State == "" { previous.State = QuotaUnknown }
	evidence := QuotaEvidence{
		Resource: resource, Window: window, ObservedAt: observedAt.UTC(),
		WindowStart: time.Date(observedAt.UTC().Year(), observedAt.UTC().Month(), observedAt.UTC().Day(), 0, 0, 0, 0, time.UTC),
		ResetAt: time.Date(observedAt.UTC().Year(), observedAt.UTC().Month(), observedAt.UTC().Day()+1, 0, 0, 0, 0, time.UTC),
		Source: source, Exact: true, AuthoritativeForLimit: true, HardLimitSignal: true,
	}
	assessment := AssessQuota(evidence, now, c.Policy)
	if assessment.State != QuotaTakeover { return errors.New("D1 hard-limit evidence did not qualify for takeover") }
	doc.Evidence[key], doc.Assessments[key] = evidence, assessment
	if previous.State != QuotaTakeover {
		doc.Transitions = append(doc.Transitions, QuotaTransition{
			ID: key + "/" + observedAt.UTC().Format(time.RFC3339Nano),
			Resource: resource, Window: window, From: previous.State, To: QuotaTakeover,
			Reason: assessment.Reason, OccurredAt: observedAt.UTC(),
		})
	}
	if len(doc.Transitions) > quotaStateMaxTransitions {
		doc.Transitions = append([]QuotaTransition(nil), doc.Transitions[len(doc.Transitions)-quotaStateMaxTransitions:]...)
	}
	return c.Store.Save(doc)
}

// Restore returns a resource to primary only after exact authoritative evidence
// proves a new quota window, three healthy D1 probes, and completed replay.
func (c *LifecycleController) Restore(resource string, evidence QuotaEvidence, previousWindowStart, now time.Time, healthyProbes int, reconciliationComplete bool) (bool, error) {
	if c == nil || c.Store == nil || c.Policy.Validate() != nil {
		return false, errors.New("continuity lifecycle controller is not configured")
	}
	if !validD1Resource(resource) || evidence.Resource != resource || evidence.Window != QuotaWindowDaily {
		return false, errors.New("recovery evidence does not match the D1 resource")
	}
	if !evidence.Exact || !evidence.AuthoritativeForLimit {
		return false, nil
	}
	if !CanFailback(evidence, previousWindowStart, now, healthyProbes, reconciliationComplete, c.Policy) {
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	doc, err := c.Store.Load()
	if err != nil { return false, err }
	key := resource + "/" + string(QuotaWindowDaily)
	previous := doc.Assessments[key]
	if previous.State != QuotaTakeover && previous.State != QuotaRecovering {
		return false, nil
	}
	assessment := AssessQuota(evidence, now, c.Policy)
	if assessment.State != QuotaPrimary { return false, nil }
	doc.Evidence[key], doc.Assessments[key] = evidence, assessment
	doc.Transitions = append(doc.Transitions, QuotaTransition{
		ID: fmt.Sprintf("%s/%s", key, now.UTC().Format(time.RFC3339Nano)),
		Resource: resource, Window: QuotaWindowDaily, From: previous.State, To: QuotaPrimary,
		Reason: "verified D1 recovery, healthy probes and completed reconciliation", OccurredAt: now.UTC(),
	})
	if len(doc.Transitions) > quotaStateMaxTransitions {
		doc.Transitions = append([]QuotaTransition(nil), doc.Transitions[len(doc.Transitions)-quotaStateMaxTransitions:]...)
	}
	if err := c.Store.Save(doc); err != nil { return false, err }
	return true, nil
}


// RestoreAfterProbes returns one D1 resource to primary only after the UTC
// daily window has advanced, Main has completed journal reconciliation, and
// three independent primary probes have succeeded. Probe evidence proves
// availability, not quota consumption, so it deliberately does not fabricate
// usage counters or claim authoritative usage telemetry.
func (c *LifecycleController) RestoreAfterProbes(resource string, windowStart, observedAt, now time.Time, healthyProbes int, reconciliationComplete bool) (bool, error) {
	if c == nil || c.Store == nil || c.Policy.Validate() != nil {
		return false, errors.New("continuity lifecycle controller is not configured")
	}
	if !validD1Resource(resource) || healthyProbes != 3 || !reconciliationComplete || windowStart.IsZero() || observedAt.IsZero() {
		return false, errors.New("D1 recovery requires three probes and completed reconciliation")
	}
	if now.IsZero() { return false, errors.New("D1 recovery observation time is required") }
	now = now.UTC()
	windowStart = windowStart.UTC()
	observedAt = observedAt.UTC()
	expectedWindowStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if !windowStart.Equal(expectedWindowStart) || windowStart.After(now) ||
		observedAt.Before(windowStart) || observedAt.After(now.Add(time.Minute)) ||
		now.Sub(observedAt) > c.Policy.MaxSampleAge {
		return false, errors.New("D1 recovery probe evidence is stale or outside the current UTC daily window")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	doc, err := c.Store.Load()
	if err != nil { return false, err }
	key := resource + "/" + string(QuotaWindowDaily)
	previous := doc.Assessments[key]
	priorEvidence := doc.Evidence[key]
	if previous.State != QuotaTakeover && previous.State != QuotaRecovering {
		return false, nil
	}
	if priorEvidence.WindowStart.IsZero() || !windowStart.After(priorEvidence.WindowStart) {
		return false, nil
	}
	evidence := QuotaEvidence{
		Resource: resource, Window: QuotaWindowDaily,
		ObservedAt: observedAt, WindowStart: windowStart,
		ResetAt: windowStart.Add(24 * time.Hour),
		Source: "main.d1-recovery-probes", Exact: true,
		AuthoritativeForLimit: false, HardLimitSignal: false,
	}
	assessment := QuotaAssessment{
		State: QuotaPrimary, Reason: "new UTC daily window, three successful primary D1 probes and completed journal reconciliation",
		Resource: resource, Window: QuotaWindowDaily, ObservedAt: observedAt,
	}
	doc.Evidence[key], doc.Assessments[key] = evidence, assessment
	doc.Transitions = append(doc.Transitions, QuotaTransition{
		ID: key + "/" + observedAt.Format(time.RFC3339Nano),
		Resource: resource, Window: QuotaWindowDaily, From: previous.State,
		To: QuotaPrimary, Reason: assessment.Reason, OccurredAt: observedAt,
	})
	if len(doc.Transitions) > quotaStateMaxTransitions {
		doc.Transitions = append([]QuotaTransition(nil), doc.Transitions[len(doc.Transitions)-quotaStateMaxTransitions:]...)
	}
	if err := c.Store.Save(doc); err != nil { return false, err }
	return true, nil
}


// Status returns the persisted resource-specific continuity assessment.
func (c *LifecycleController) Status(resource string) (QuotaAssessment, error) {
	if c == nil || c.Store == nil || c.Policy.Validate() != nil {
		return QuotaAssessment{}, errors.New("continuity lifecycle controller is not configured")
	}
	if !validD1Resource(resource) {
		return QuotaAssessment{}, errors.New("unsupported D1 continuity resource")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	doc, err := c.Store.Load()
	if err != nil { return QuotaAssessment{}, err }
	key := resource + "/" + string(QuotaWindowDaily)
	assessment, ok := doc.Assessments[key]
	if !ok {
		return QuotaAssessment{State: QuotaUnknown, Resource: resource, Window: QuotaWindowDaily, Reason: "no quota evidence recorded"}, nil
	}
	return assessment, nil
}
