package federationrelay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fakeMain struct{
	envelope ExecutionEnvelope
	executionErr error
	executionCalls int
	ackErr error
	ackCalls int
	acks []Acknowledgment
}
func (f *fakeMain)Execution(_ context.Context,_ Job)(ExecutionEnvelope,error){f.executionCalls++;return f.envelope,f.executionErr}
func (f *fakeMain)Acknowledge(_ context.Context,ack Acknowledgment)error{
	f.ackCalls++;f.acks=append(f.acks,ack)
	if f.ackErr!=nil{err:=f.ackErr;f.ackErr=nil;return err}
	return nil
}
type fakeDeliverer struct{status int;err error;calls int}
func (f *fakeDeliverer)Deliver(context.Context,ExecutionEnvelope)(int,error){f.calls++;return f.status,f.err}

func envelopeFor(job Job)ExecutionEnvelope{
	return ExecutionEnvelope{Version:1,JobID:job.ID,DeliveryID:job.DeliveryID,LeaseToken:job.LeaseToken,Attempt:job.Attempt,
		LeaseExpiresAt: time.Now().UTC().Add(90*time.Second),
		InboxURL:"https://social.example/inbox",Method:"POST",
		Headers:map[string]string{"content-type":`application/ld+json; profile="https://www.w3.org/ns/activitystreams"`,"date":"Mon, 28 Dec 2026 12:00:00 GMT","digest":"SHA-256=abc","signature":"keyId=\"https://api.blueski.top/ap/actors/1#main-key\",signature=\"abc\""},
		Body:`{"id":"https://api.blueski.top/ap/activities/ack_job","type":"Create"}`}
}

func TestExecutionEnvelopeAcceptsFreshLeaseForDelayedSpoolJob(t *testing.T) {
	now := time.Now().UTC()
	// The VPS may sleep for most of the 15-minute metadata TTL before waking.
	// Main then issues a new 90-second lease, unrelated to the original offer time.
	job := testJob("delayed_spool_job", now.Add(-10*time.Minute), now.Add(5*time.Minute))
	envelope := envelopeFor(job)
	envelope.Body = strings.Replace(envelope.Body, "/ack_job", "/"+job.ID, 1)
	if err := envelope.Validate(job); err != nil {
		t.Fatalf("fresh Main lease for delayed spool job was rejected: %v", err)
	}
}

func TestExecutionEnvelopeRejectsLeaseDeadlineBeyondMainWindow(t *testing.T) {
	now := time.Now().UTC()
	job := testJob("overlong_lease", now.Add(-10*time.Minute), now.Add(5*time.Minute))
	envelope := envelopeFor(job)
	envelope.LeaseExpiresAt = now.Add(2 * time.Minute)
	if err := envelope.Validate(job); err == nil {
		t.Fatal("lease deadline beyond Main's maximum window was accepted")
	}
}

func TestExecutionEnvelopeRejectsLeaseWithInsufficientRemainingTime(t *testing.T) {
	now := time.Now().UTC()
	job := testJob("lease_window", now.Add(-time.Second), now.Add(10*time.Minute))
	envelope := envelopeFor(job)
	envelope.LeaseExpiresAt = now.Add(10 * time.Second)
	if err := envelope.Validate(job); !errors.Is(err, ErrLeaseExpiring) {
		t.Fatalf("expected expiring lease rejection, got %v", err)
	}
}

func TestWorkerAcknowledgesExpiringEnvelopeWithoutRemotePost(t *testing.T) {
	now := time.Now().UTC()
	spool, err := NewSpool(t.TempDir(), 1<<20, 4)
	if err != nil { t.Fatal(err) }
	job := testJob("expiring_job", now.Add(-time.Second), now.Add(10*time.Minute))
	if err := spool.Put(job, now); err != nil { t.Fatal(err) }
	envelope := envelopeFor(job)
	envelope.LeaseExpiresAt = now.Add(10 * time.Second)
	main := &fakeMain{envelope: envelope}
	deliverer := &fakeDeliverer{status: 202}
	worker, err := NewWorker(spool, main, deliverer)
	if err != nil { t.Fatal(err) }
	if _, err := worker.ProcessBatch(context.Background()); err != nil { t.Fatal(err) }
	if deliverer.calls != 0 { t.Fatalf("expired lease reached remote inbox: %d calls", deliverer.calls) }
	if main.ackCalls != 1 || main.acks[0].Outcome != "expired" {
		t.Fatalf("expected one durable expired acknowledgment, got %+v", main.acks)
	}
	entries, err := spool.List(now.Add(time.Second))
	if err != nil { t.Fatal(err) }
	if len(entries) != 0 { t.Fatalf("spool entry remains after durable Main acknowledgment: %+v", entries) }
}

type roundTripperFunc func(*http.Request) (*http.Response, error)
func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPDelivererDoesNotPostWhenLeaseIsNearExpiry(t *testing.T) {
	calls := 0
	deliverer := &HTTPDeliverer{client: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 202, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}}
	envelope := ExecutionEnvelope{
		LeaseExpiresAt: time.Now().UTC().Add(10 * time.Second),
		InboxURL: "https://example.com/inbox",
		Method: "POST",
		Body: `{"id":"https://api.blueski.top/ap/activities/test","type":"Create"}`,
		Headers: map[string]string{"content-type": `application/ld+json; profile="https://www.w3.org/ns/activitystreams"`, "date":"Mon, 28 Dec 2026 12:00:00 GMT", "digest":"SHA-256=abc", "signature":"signature"},
	}
	if _, err := deliverer.Deliver(context.Background(), envelope); !errors.Is(err, ErrLeaseExpiring) {
		t.Fatalf("expected delivery to be refused before network I/O, got %v", err)
	}
	if calls != 0 { t.Fatalf("remote POST occurred with an expiring lease: %d calls", calls) }
}

func TestWorkerPersistsRemoteResultAndRetriesOnlyMainAck(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	job:=testJob("ack_job",now.Add(-time.Second),now.Add(10*time.Minute))
	if err:=spool.Put(job,now);err!=nil{t.Fatal(err)}
	main:=&fakeMain{envelope:envelopeFor(job),ackErr:errors.New("Main D1 temporarily unavailable")}
	deliverer:=&fakeDeliverer{status:202}
	worker,err:=NewWorker(spool,main,deliverer);if err!=nil{t.Fatal(err)}
	if _,err:=worker.ProcessBatch(context.Background());err==nil{t.Fatal("expected durable Main ack failure")}
	time.Sleep(5100*time.Millisecond)
	if deliverer.calls!=1||main.executionCalls!=1||main.ackCalls!=1{t.Fatalf("unexpected first attempt: deliver=%d execution=%d ack=%d",deliverer.calls,main.executionCalls,main.ackCalls)}
	entries,err:=spool.List(time.Now());if err!=nil||len(entries)!=1||entries[0].Result==nil||entries[0].Result.Outcome!="delivered"{t.Fatalf("remote result not durably retained: %+v %v",entries,err)}
	if _,err:=worker.ProcessBatch(context.Background());err!=nil{t.Fatal(err)}
	if deliverer.calls!=1||main.executionCalls!=1||main.ackCalls!=2{t.Fatalf("ack retry repeated remote POST: deliver=%d execution=%d ack=%d",deliverer.calls,main.executionCalls,main.ackCalls)}
	entries,err=spool.List(time.Now());if err!=nil||len(entries)!=0{t.Fatalf("durably acknowledged relay item not deleted: %+v %v",entries,err)}
	if main.acks[0].LeaseToken!=job.LeaseToken||main.acks[1].Outcome!="delivered"||main.acks[1].HTTPStatus!=202{t.Fatalf("ack did not preserve lease/result: %+v",main.acks)}
}

func TestWorkerDiscardsStaleLeaseWithoutDelivery(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	job:=testJob("stale_job",now.Add(-time.Second),now.Add(10*time.Minute));if err:=spool.Put(job,now);err!=nil{t.Fatal(err)}
	main:=&fakeMain{executionErr:ErrStaleLease};deliverer:=&fakeDeliverer{status:202}
	worker,_:=NewWorker(spool,main,deliverer)
	if _,err:=worker.ProcessBatch(context.Background());err!=nil{t.Fatal(err)}
	entries,err:=spool.List(time.Now());if err!=nil||len(entries)!=0||deliverer.calls!=0{t.Fatalf("stale lease was delivered or retained: entries=%+v calls=%d err=%v",entries,deliverer.calls,err)}
}

func TestWorkerAcknowledgesRetryableRemoteFailureToMain(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	job:=testJob("retry_job",now.Add(-time.Second),now.Add(10*time.Minute));if err:=spool.Put(job,now);err!=nil{t.Fatal(err)}
	env:=envelopeFor(job);env.Body=`{"id":"https://api.blueski.top/ap/activities/retry_job","type":"Create"}`
	main:=&fakeMain{envelope:env};deliverer:=&fakeDeliverer{status:503}
	worker,_:=NewWorker(spool,main,deliverer)
	if _,err:=worker.ProcessBatch(context.Background());err!=nil{t.Fatal(err)}
	if len(main.acks)!=1||main.acks[0].Outcome!="retry"||main.acks[0].HTTPStatus!=503{t.Fatalf("retryable remote failure not acknowledged: %+v",main.acks)}
}

func TestWorkerDoesNotRepeatAmbiguousPostAfterRestart(t *testing.T){
	now:=time.Now().UTC();dir:=t.TempDir();spool,err:=NewSpool(dir,1<<20,8);if err!=nil{t.Fatal(err)}
	job:=testJob("ambiguous_job",now.Add(-time.Second),now.Add(10*time.Minute))
	if err:=spool.Put(job,now);err!=nil{t.Fatal(err)}
	if err:=spool.MarkDeliveryStarted(job.ID);err!=nil{t.Fatal(err)}
	reopened,err:=NewSpool(dir,1<<20,8);if err!=nil{t.Fatal(err)}
	main:=&fakeMain{};deliverer:=&fakeDeliverer{status:202}
	worker,_:=NewWorker(reopened,main,deliverer)
	if _,err:=worker.ProcessBatch(context.Background());err!=nil{t.Fatal(err)}
	if deliverer.calls!=0||main.executionCalls!=0||main.ackCalls!=1{t.Fatalf("ambiguous delivery was repeated: deliver=%d execution=%d ack=%d",deliverer.calls,main.executionCalls,main.ackCalls)}
	if main.acks[0].Outcome!="retry"||main.acks[0].HTTPStatus!=0{t.Fatalf("ambiguous delivery must be acknowledged as retry: %+v",main.acks[0])}
	entries,err:=reopened.List(time.Now());if err!=nil||len(entries)!=0{t.Fatalf("ambiguous job was not removed after durable Main ack: %+v %v",entries,err)}
}

func TestSpoolRetryBackoffIsDurableAndBounded(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	job:=testJob("backoff_job",now.Add(-time.Second),now.Add(10*time.Minute));if err:=spool.Put(job,now);err!=nil{t.Fatal(err)}
	for i:=0;i<5;i++{if err:=spool.ScheduleRetry(job.ID,now);err!=nil{t.Fatal(err)}}
	entries,err:=spool.List(now);if err!=nil||len(entries)!=1{t.Fatalf("retry metadata missing: %+v %v",entries,err)}
	if entries[0].RetryCount!=5||!entries[0].NextAttemptAt.Equal(job.ExpiresAt){t.Fatalf("retry schedule was not capped at expiry: %+v",entries[0])}
}
