package quota

import (
	"errors"
	"math"
	"strings"
	"time"
)

// QuotaWindow identifies a provider allowance window. Daily and monthly windows
// are deliberately independent: exhausting one must not disable another resource.
type QuotaWindow string

const (
	QuotaWindowDaily   QuotaWindow = "daily"
	QuotaWindowMonthly QuotaWindow = "monthly"
)

type QuotaState string

const (
	QuotaUnknown    QuotaState = "unknown"
	QuotaPrimary    QuotaState = "primary"
	QuotaDegraded   QuotaState = "degraded"
	QuotaTakeover   QuotaState = "takeover"
	QuotaRecovering QuotaState = "recovering"
)

// QuotaEvidence is an aggregate, privacy-minimized observation. Source names
// the provider endpoint or independently observed error classifier. Exact must
// be false for sampled/estimated analytics; estimates may warn but cannot prove
// that a hard quota has been reached.
type QuotaEvidence struct {
	Resource        string      `json:"resource"`
	Window          QuotaWindow `json:"window"`
	Used            float64     `json:"used"`
	Limit           float64     `json:"limit"`
	ObservedAt      time.Time   `json:"observedAt"`
	WindowStart     time.Time   `json:"windowStart"`
	ResetAt         time.Time   `json:"resetAt"`
	Source          string      `json:"source"`
	Exact           bool        `json:"exact"`
	AuthoritativeForLimit bool   `json:"authoritativeForLimit"`
	HardLimitSignal bool        `json:"hardLimitSignal"`
}

// QuotaPolicy is configured per resource/window from verified account entitlements.
// No free-tier allowance is hard-coded into this policy package.

type QuotaSignal struct {
	Resource                  string      `json:"resource"`
	Window                    QuotaWindow `json:"window"`
	HardLimit                 bool        `json:"hardLimit"`
	RequiresSpendLimitCheck   bool        `json:"requiresSpendLimitCheck"`
	Reason                    string      `json:"reason"`
}

// ClassifyCloudflareQuotaFailure recognises only documented quota signals.
// Unknown Worker errors (including ordinary exceptions and CPU/memory errors)
// must not trigger quota takeover.
func ClassifyCloudflareQuotaFailure(workerErrorCode int, d1ErrorMessage string) QuotaSignal {
	switch workerErrorCode {
	case 1027:
		return QuotaSignal{Resource:"workers.requests",Window:QuotaWindowDaily,HardLimit:true,Reason:"Cloudflare Worker daily free-tier request limit (Error 1027)"}
	case 1103:
		return QuotaSignal{Resource:"workers.spending",Window:QuotaWindowMonthly,RequiresSpendLimitCheck:true,Reason:"Worker execution blocked; verify configured spending limit before treating as monthly quota exhaustion"}
	}
	d1Message := strings.TrimSpace(d1ErrorMessage)
	d1Message = strings.TrimPrefix(d1Message, "D1_ERROR: ")
	d1Message = strings.TrimSpace(d1Message)
	switch d1Message {
	case "Your account has exceeded D1's free tier daily row read limit. Upgrade to a paid plan or wait until tomorrow (midnight UTC) to continue.":
		return QuotaSignal{Resource:"d1.rows_read",Window:QuotaWindowDaily,HardLimit:true,Reason:"Cloudflare D1 daily row-read limit"}
	case "Your account has exceeded D1's free tier daily row write limit. Upgrade to a paid plan or wait until tomorrow (midnight UTC) to continue.":
		return QuotaSignal{Resource:"d1.rows_written",Window:QuotaWindowDaily,HardLimit:true,Reason:"Cloudflare D1 daily row-write limit"}
	}
	return QuotaSignal{Reason:"no documented quota exhaustion signal matched"}
}

type QuotaPolicy struct {
	WarningFraction  float64
	CriticalFraction float64
	MaxSampleAge     time.Duration
}

type QuotaAssessment struct {
	State      QuotaState `json:"state"`
	Fraction   float64    `json:"fraction,omitempty"`
	Reason     string     `json:"reason"`
	Resource   string     `json:"resource,omitempty"`
	Window     QuotaWindow `json:"window,omitempty"`
	ObservedAt time.Time  `json:"observedAt,omitempty"`
}

func (p QuotaPolicy) Validate() error {
	if p.WarningFraction <= 0 || p.WarningFraction >= 1 ||
		p.CriticalFraction <= p.WarningFraction || p.CriticalFraction > 1 ||
		p.MaxSampleAge <= 0 {
		return errors.New("invalid quota policy thresholds or sample age")
	}
	return nil
}

// AssessQuota fails closed on absent, malformed, stale or estimated evidence.
// A provider-classified hard-limit response is actionable even when a usage
// counter is delayed, but only for the exact resource named by the classifier.
// Numeric usage may trigger takeover only when both the counter and configured
// limit are authoritative for the same quota definition.
func AssessQuota(e QuotaEvidence, now time.Time, p QuotaPolicy) QuotaAssessment {
	out := QuotaAssessment{State: QuotaUnknown, Reason: "quota evidence unavailable", Resource: e.Resource, Window: e.Window, ObservedAt: e.ObservedAt}
	if p.Validate() != nil {
		out.Reason = "quota policy invalid"
		return out
	}
	if e.Resource == "" || (e.Window != QuotaWindowDaily && e.Window != QuotaWindowMonthly) || e.Source == "" {
		out.Reason = "quota evidence identity incomplete"
		return out
	}
	if e.ObservedAt.IsZero() || e.ObservedAt.After(now) || now.Sub(e.ObservedAt) > p.MaxSampleAge {
		out.Reason = "quota sample is missing, future-dated or stale"
		return out
	}
	if e.HardLimitSignal {
		out.State, out.Reason = QuotaTakeover, "fresh provider or independent probe classified a hard limit for this resource"
		return out
	}
	if math.IsNaN(e.Used) || math.IsInf(e.Used, 0) || math.IsNaN(e.Limit) || math.IsInf(e.Limit, 0) || e.Used < 0 || e.Limit <= 0 {
		out.Reason = "quota counters are invalid"
		return out
	}
	if e.WindowStart.IsZero() || e.ResetAt.IsZero() || !e.ResetAt.After(e.WindowStart) {
		out.Reason = "quota window boundaries are not verified"
		return out
	}
	out.Fraction = e.Used / e.Limit
	if out.Fraction > 1 {
		out.Fraction = 1
	}
	if e.Exact && e.AuthoritativeForLimit && e.Used >= e.Limit {
		out.State, out.Reason = QuotaTakeover, "exact usage reached the configured resource limit"
		return out
	}
	if out.Fraction >= p.CriticalFraction {
		out.State, out.Reason = QuotaDegraded, "usage is at or above the critical threshold; shed nonessential work"
		return out
	}
	if out.Fraction >= p.WarningFraction {
		out.State, out.Reason = QuotaDegraded, "usage is at or above the warning threshold; preserve capacity"
		return out
	}
	if !e.Exact {
		out.State, out.Reason = QuotaDegraded, "estimated usage is advisory only; exact hard-limit evidence is unavailable"
		return out
	}
	out.State, out.Reason = QuotaPrimary, "exact usage is below configured thresholds"
	return out
}

// CanFailback requires proof that the provider window advanced beyond the
// exhausted window, fresh exact usage, healthy primary probes, and completed
// reconciliation. A wall-clock guess at midnight/month-end is never enough.
func CanFailback(current QuotaEvidence, previousWindowStart time.Time, now time.Time, healthyProbeCount int, reconciliationComplete bool, p QuotaPolicy) bool {
	if !reconciliationComplete || healthyProbeCount < 3 || p.Validate() != nil {
		return false
	}
	assessment := AssessQuota(current, now, p)
	if assessment.State != QuotaPrimary || !current.Exact {
		return false
	}
	if previousWindowStart.IsZero() || !current.WindowStart.After(previousWindowStart) {
		return false
	}
	if current.ObservedAt.Before(current.WindowStart) || current.ObservedAt.After(now) {
		return false
	}
	return true
}
