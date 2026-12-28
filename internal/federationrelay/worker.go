package federationrelay

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

var (
	ErrStaleLease = errors.New("Main federation relay lease is stale")
	ErrLeaseExpiring = errors.New("Main federation relay lease has insufficient time remaining")
)

type ExecutionEnvelope struct {
	Version int `json:"version"`
	JobID string `json:"job_id"`
	DeliveryID string `json:"delivery_id"`
	LeaseToken string `json:"lease_token"`
	Attempt int `json:"attempt"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	InboxURL string `json:"inbox_url"`
	Method string `json:"method"`
	Headers map[string]string `json:"headers"`
	FallbackHeaders map[string]string `json:"fallback_headers,omitempty"`
	Body string `json:"body"`
}

type Acknowledgment struct {
	Version int `json:"version"`
	JobID string `json:"job_id"`
	DeliveryID string `json:"delivery_id"`
	IdempotencyKey string `json:"idempotency_key"`
	LeaseToken string `json:"lease_token"`
	Outcome string `json:"outcome"`
	Attempt int `json:"attempt"`
	AcknowledgedAt time.Time `json:"acknowledged_at"`
	HTTPStatus int `json:"http_status,omitempty"`
}

type MainClient interface {
	Execution(context.Context,Job)(ExecutionEnvelope,error)
	Acknowledge(context.Context,Acknowledgment)error
}

type Deliverer interface {
	Deliver(context.Context,ExecutionEnvelope)(int,error)
}

type Worker struct {
	spool *Spool
	main MainClient
	deliverer Deliverer
	logger *slog.Logger
	batch int
}

func NewWorker(spool *Spool,main MainClient,deliverer Deliverer)(*Worker,error){
	if spool==nil||main==nil||deliverer==nil{return nil,errors.New("federation relay worker requires spool, Main client and deliverer")}
	return &Worker{spool:spool,main:main,deliverer:deliverer,logger:slog.Default(),batch:25},nil
}

func (w *Worker) ProcessBatch(ctx context.Context) (int, error) {
	now := time.Now().UTC()
	entries, err := w.spool.List(now)
	if err != nil {
		return 0, err
	}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var mu sync.Mutex
	processed := 0
	var firstErr error
	for i, entry := range entries {
		if i >= w.batch {
			break
		}
		if !entry.NextAttemptAt.IsZero() && entry.NextAttemptAt.After(now) {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return processed, ctx.Err()
		}
		wg.Add(1)
		go func(entry Entry) {
			defer wg.Done()
			defer func() { <-sem }()
			done, processErr := w.processEntry(ctx, entry)
			mu.Lock()
			if done {
				processed++
			}
			if processErr != nil && firstErr == nil {
				firstErr = processErr
			}
			mu.Unlock()
		}(entry)
	}
	wg.Wait()
	return processed, firstErr
}

func (w *Worker) processEntry(ctx context.Context, entry Entry) (bool, error) {
	if entry.Result != nil {
		if err := w.ackAndDelete(ctx, entry.Job, *entry.Result); err != nil {
			if errors.Is(err, ErrStaleLease) {
				_ = w.spool.Delete(entry.Job.ID)
				return true, nil
			}
			_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
			return true, err
		}
		return true, nil
	}
	if entry.DeliveryStarted {
		// A restart after the pre-send marker leaves an ambiguous remote POST.
		// Never repeat it; report retry to Main and let its D1 policy decide.
		result := Result{Outcome: "retry", AcknowledgedAt: time.Now().UTC()}
		if err := w.spool.SetResult(entry.Job.ID, result, time.Now().UTC()); err != nil {
			_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
			return false, err
		}
		if err := w.ackAndDelete(ctx, entry.Job, result); err != nil {
			if errors.Is(err, ErrStaleLease) {
				_ = w.spool.Delete(entry.Job.ID)
				return true, nil
			}
			_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
			return true, err
		}
		return true, nil
	}
	envelope, err := w.main.Execution(ctx, entry.Job)
	if errors.Is(err, ErrStaleLease) {
		_ = w.spool.Delete(entry.Job.ID)
		return true, nil
	}
	if err != nil {
		_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
		return false, err
	}
	if err := envelope.Validate(entry.Job); err != nil {
		outcome := "dead"
		if errors.Is(err, ErrLeaseExpiring) { outcome = "expired" }
		result := Result{Outcome: outcome, AcknowledgedAt: time.Now().UTC()}
		if setErr := w.spool.SetResult(entry.Job.ID, result, time.Now().UTC()); setErr != nil {
			_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
			return false, setErr
		}
		if ackErr := w.ackAndDelete(ctx, entry.Job, result); ackErr != nil {
			if errors.Is(ackErr, ErrStaleLease) {
				_ = w.spool.Delete(entry.Job.ID)
				return true, nil
			}
			_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
			return true, ackErr
		}
		return true, nil
	}
	if err := w.spool.MarkDeliveryStarted(entry.Job.ID); err != nil {
		_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
		return false, err
	}
	status, deliveryErr := w.deliverer.Deliver(ctx, envelope)
	outcome := "retry"
	if deliveryErr == nil && status >= 200 && status < 300 {
		outcome = "delivered"
	} else if deliveryErr == nil && (status == 404 || status == 410 || (status >= 400 && status < 500 && status != 408 && status != 425 && status != 429)) {
		outcome = "dead"
	}
	result := Result{Outcome: outcome, HTTPStatus: status, AcknowledgedAt: time.Now().UTC()}
	if setErr := w.spool.SetResult(entry.Job.ID, result, time.Now().UTC()); setErr != nil {
		// DeliveryStarted is durable. A later pass acknowledges an ambiguous
		// retry instead of issuing a second remote POST.
		_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
		return false, setErr
	}
	if ackErr := w.ackAndDelete(ctx, entry.Job, result); ackErr != nil {
		if errors.Is(ackErr, ErrStaleLease) {
			_ = w.spool.Delete(entry.Job.ID)
			return true, nil
		}
		_ = w.spool.ScheduleRetry(entry.Job.ID, time.Now().UTC())
		return true, ackErr
	}
	return true, nil
}

func (w *Worker) ackAndDelete(ctx context.Context,job Job,result Result)error{
	ack:=Acknowledgment{Version:1,JobID:job.ID,DeliveryID:job.DeliveryID,IdempotencyKey:job.IdempotencyKey,
		LeaseToken:job.LeaseToken,Outcome:result.Outcome,Attempt:job.Attempt,AcknowledgedAt:result.AcknowledgedAt,HTTPStatus:result.HTTPStatus}
	if err:=w.main.Acknowledge(ctx,ack);err!=nil{return err}
	return w.spool.Delete(job.ID)
}

func (e ExecutionEnvelope) Validate(job Job) error {
	if e.Version != 1 || e.JobID != job.ID || e.DeliveryID != job.DeliveryID || e.LeaseToken != job.LeaseToken ||
		e.Attempt != job.Attempt || e.Method != "POST" || len(e.Body) < 2 || len(e.Body) > 256*1024 || !json.Valid([]byte(e.Body)) {
		return errors.New("invalid or stale federation execution envelope")
	}
	now := time.Now().UTC()
	// A relay job may sit in the VPS spool while Instabox sleeps. Main issues
	// the 90-second D1 lease only when the relay later requests execution, so
	// the fresh lease deadline must be bounded against now, never job.CreatedAt.
	if e.LeaseExpiresAt.IsZero() || e.LeaseExpiresAt.After(now.Add(95*time.Second)) {
		return errors.New("invalid federation execution lease deadline")
	}
	if !e.LeaseExpiresAt.After(now.Add(25*time.Second)) {
		return ErrLeaseExpiring
	}
	var activity map[string]any
	if err := json.Unmarshal([]byte(e.Body), &activity); err != nil || activity["id"] != job.ActivityID {
		return errors.New("federation execution body does not match the leased activity")
	}
	if _, err := validateInboxURL(e.InboxURL); err != nil {
		return errors.New("unsafe federation relay inbox URL")
	}
	if !validActivityPubHeaders(e.Headers) {
		return errors.New("missing or invalid ActivityPub signature headers")
	}
	if len(e.FallbackHeaders) > 0 && !validActivityPubHeaders(e.FallbackHeaders) {
		return errors.New("invalid fallback ActivityPub signature headers")
	}
	return nil
}

func validActivityPubHeaders(headers map[string]string) bool {
	if headers["content-type"] != "application/ld+json; profile=\"https://www.w3.org/ns/activitystreams\"" || headers["signature"] == "" {
		return false
	}
	for key, value := range headers {
		if key != "content-type" && key != "date" && key != "digest" && key != "content-digest" && key != "signature-input" && key != "signature" {
			return false
		}
		if strings.ContainsAny(value, "\r\n") {
			return false
		}
	}
	legacy := headers["date"] != "" && headers["digest"] != ""
	modern := headers["content-digest"] != "" && headers["signature-input"] != ""
	return legacy || modern
}
func (w *Worker) Run(ctx context.Context){
	ticker:=time.NewTicker(2*time.Second);defer ticker.Stop()
	for{
		batchCtx,cancel:=context.WithTimeout(ctx,25*time.Second)
		processed,err:=w.ProcessBatch(batchCtx)
		cancel()
		if err!=nil&&ctx.Err()==nil{w.logger.Warn("optional federation relay batch deferred; Main direct delivery remains authoritative")}
		if err==nil&&processed>0{w.logger.Info("optional federation relay batch processed","count",processed)}
		select{case <-ctx.Done():return;case <-ticker.C:}
	}
}
