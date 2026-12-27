package main

import (
	"context"
	"errors"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

const workerDailyQuotaKey = "workers.requests/daily"

type WorkerUsageFetcher interface {
	FetchWorkerUsage(context.Context, string, time.Time, time.Time) (CloudflareWorkerUsage, error)
}

// QuotaObserver is advisory: sampled Workers Analytics can raise warnings but
// is never marked authoritative for a hard quota takeover. A fresh edge error
// classifier is required for hard-limit evidence.
type QuotaObserver struct {
	Client     WorkerUsageFetcher
	Store      *QuotaStateStore
	ScriptName string
	DailyLimit float64
	Policy     QuotaPolicy
	Interval   time.Duration
	Now        func() time.Time
}

func (o *QuotaObserver) ObserveOnce(ctx context.Context) error {
	if o == nil || o.Client == nil || o.Store == nil || strings.TrimSpace(o.ScriptName) == "" {
		return errors.New("quota observer is not configured")
	}
	now := time.Now().UTC()
	if o.Now != nil {
		now = o.Now().UTC()
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	usage, err := o.Client.FetchWorkerUsage(ctx, o.ScriptName, start, now)
	if err != nil {
		return err
	}
	if usage.Requests < 0 || usage.SampleInterval <= 0 || math.IsNaN(usage.SampleInterval) || math.IsInf(usage.SampleInterval, 0) || usage.From.IsZero() || usage.To.IsZero() || usage.From.Before(start) || usage.From.After(usage.To) || usage.To.Before(start) || usage.To.After(now.Add(time.Minute)) {
		return errors.New("Cloudflare returned invalid Worker usage telemetry")
	}
	evidence := QuotaEvidence{
		Resource: "workers.requests", Window: QuotaWindowDaily,
		Used: float64(usage.Requests), Limit: o.DailyLimit,
		ObservedAt: usage.To, WindowStart: start, ResetAt: start.Add(24*time.Hour),
		Source: usage.Source, Exact: usage.Exact,
		// Adaptive Analytics is not billing authority. Never set this true here.
		AuthoritativeForLimit: false, HardLimitSignal: false,
	}
	assessment := AssessQuota(evidence, now, o.Policy)
	doc, err := o.Store.Load()
	if err != nil {
		return err
	}
	previous, hadPrevious := doc.Assessments[workerDailyQuotaKey]
	if !hadPrevious { previous.State = QuotaUnknown }
	doc.Evidence[workerDailyQuotaKey] = evidence
	doc.Assessments[workerDailyQuotaKey] = assessment
	if !hadPrevious || previous.State != assessment.State {
		doc.Transitions = append(doc.Transitions, QuotaTransition{
			ID: workerDailyQuotaKey + "/" + now.Format(time.RFC3339Nano),
			Resource: evidence.Resource, Window: evidence.Window,
			From: previous.State, To: assessment.State, Reason: assessment.Reason,
			OccurredAt: now,
		})
		if len(doc.Transitions) > quotaStateMaxTransitions {
			doc.Transitions = append([]QuotaTransition(nil), doc.Transitions[len(doc.Transitions)-quotaStateMaxTransitions:]...)
		}
	}
	return o.Store.Save(doc)
}

func (o *QuotaObserver) Run(ctx context.Context) {
	interval := o.Interval
	if interval < time.Minute {
		interval = 5 * time.Minute
	}
	if err := o.ObserveOnce(ctx); err != nil { log.Printf("quota observer initial poll failed; last-known evidence retained") }
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := o.ObserveOnce(ctx); err != nil { log.Printf("quota observer poll failed; last-known evidence retained") }
		}
	}
}

func newQuotaObserverFromEnv(store *QuotaStateStore) (*QuotaObserver, error) {
	account := strings.TrimSpace(os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	token := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_TOKEN"))
	script := strings.TrimSpace(os.Getenv("BLUESKI_WORKER_SCRIPT_NAME"))
	if account == "" && token == "" && script == "" {
		return nil, nil
	}
	if account == "" || token == "" || script == "" || store == nil {
		return nil, errors.New("Cloudflare account, read-only token, Worker script and quota state path must all be configured")
	}
	var limit float64
	if raw := strings.TrimSpace(os.Getenv("BLUESKI_WORKER_DAILY_REQUEST_LIMIT")); raw != "" {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || parsed <= 0 || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return nil, errors.New("configured Worker daily request limit is invalid")
		}
		limit = parsed
	}
	return &QuotaObserver{
		Client: CloudflareQuotaClient{AccountID: account, APIToken: token},
		Store: store, ScriptName: script, DailyLimit: limit,
		Policy: QuotaPolicy{WarningFraction: 0.70, CriticalFraction: 0.90, MaxSampleAge: 20 * time.Minute},
		Interval: 5 * time.Minute,
	}, nil
}
