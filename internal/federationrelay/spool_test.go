package federationrelay

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testJob(id string,created,expires time.Time)Job{
	return Job{Version:1,ID:id,DeliveryID:"delivery_"+id,ActivityID:"https://api.blueski.top/ap/activities/"+id,
		IdempotencyKey:"activity:"+id,LeaseToken:"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		CreatedAt:created,ExpiresAt:expires,Attempt:0}
}

func TestSpoolTTLAndFIFOBounds(t *testing.T){
	now:=time.Now().UTC()
	spool,err:=NewSpool(t.TempDir(),1<<20,2);if err!=nil{t.Fatal(err)}
	for i,id:=range []string{"job_one","job_two"}{
		if err:=spool.Put(testJob(id,now.Add(time.Duration(i)*time.Second),now.Add(10*time.Minute)),now);err!=nil{t.Fatal(err)}
	}
	if err:=spool.Put(testJob("job_three",now.Add(2*time.Second),now.Add(10*time.Minute)),now);err!=nil{t.Fatal(err)}
	entries,err:=spool.List(now);if err!=nil{t.Fatal(err)}
	if len(entries)!=2||entries[0].Job.ID!="job_two"||entries[1].Job.ID!="job_three"{
		t.Fatalf("FIFO eviction mismatch: %+v",entries)
	}
	bytes,records,err:=spool.Usage(now);if err!=nil||bytes<=0||records!=2{t.Fatalf("Usage() = %d,%d,%v",bytes,records,err)}
}

func TestSpoolFIFOEvictionNeverRemovesStartedOrUnacknowledgedJobs(t *testing.T) {
	now := time.Now().UTC()
	spool, err := NewSpool(t.TempDir(), 1<<20, 2)
	if err != nil { t.Fatal(err) }
	started := testJob("started_job", now.Add(-3*time.Second), now.Add(10*time.Minute))
	queued := testJob("queued_job", now.Add(-2*time.Second), now.Add(10*time.Minute))
	if err := spool.Put(started, now); err != nil { t.Fatal(err) }
	if err := spool.Put(queued, now); err != nil { t.Fatal(err) }
	if err := spool.MarkDeliveryStarted(started.ID); err != nil { t.Fatal(err) }
	newer := testJob("newer_job", now.Add(-time.Second), now.Add(10*time.Minute))
	if err := spool.Put(newer, now); err != nil { t.Fatal(err) }
	entries, err := spool.List(now)
	if err != nil { t.Fatal(err) }
	if len(entries) != 2 || entries[0].Job.ID != started.ID || entries[1].Job.ID != newer.ID {
		t.Fatalf("FIFO eviction removed a started job or retained the wrong queue item: %+v", entries)
	}
	if !entries[0].DeliveryStarted { t.Fatal("started delivery marker was lost") }
}

func TestSpoolRejectsAdmissionWhenOnlyProtectedJobsRemain(t *testing.T) {
	now := time.Now().UTC()
	spool, err := NewSpool(t.TempDir(), 1<<20, 2)
	if err != nil { t.Fatal(err) }
	for _, id := range []string{"started_one", "started_two"} {
		if err := spool.Put(testJob(id, now.Add(-time.Second), now.Add(10*time.Minute)), now); err != nil { t.Fatal(err) }
		if err := spool.MarkDeliveryStarted(id); err != nil { t.Fatal(err) }
	}
	if err := spool.Put(testJob("must_reject", now, now.Add(10*time.Minute)), now); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected protected spool to reject new admission, got %v", err)
	}
	entries, err := spool.List(now)
	if err != nil { t.Fatal(err) }
	if len(entries) != 2 || entries[0].Job.ID != "started_one" || entries[1].Job.ID != "started_two" {
		t.Fatalf("protected entries were evicted under quota pressure: %+v", entries)
	}
}

func TestSpoolFIFOEvictionPreservesResultAwaitingMainAck(t *testing.T) {
	now := time.Now().UTC()
	spool, err := NewSpool(t.TempDir(), 1<<20, 2)
	if err != nil { t.Fatal(err) }
	pendingAck := testJob("pending_ack", now.Add(-3*time.Second), now.Add(10*time.Minute))
	queued := testJob("queued_for_evict", now.Add(-2*time.Second), now.Add(10*time.Minute))
	if err := spool.Put(pendingAck, now); err != nil { t.Fatal(err) }
	if err := spool.Put(queued, now); err != nil { t.Fatal(err) }
	if err := spool.MarkDeliveryStarted(pendingAck.ID); err != nil { t.Fatal(err) }
	if err := spool.SetResult(pendingAck.ID, Result{Outcome:"delivered", HTTPStatus:202, AcknowledgedAt:now}, now); err != nil { t.Fatal(err) }
	if err := spool.Put(testJob("new_after_ack", now.Add(-time.Second), now.Add(10*time.Minute)), now); err != nil { t.Fatal(err) }
	entries, err := spool.List(now)
	if err != nil { t.Fatal(err) }
	if len(entries) != 2 || entries[0].Job.ID != pendingAck.ID || entries[0].Result == nil || entries[1].Job.ID != "new_after_ack" {
		t.Fatalf("FIFO eviction removed result awaiting Main acknowledgment: %+v", entries)
	}
}

func TestSpoolRejectsExpiredAndOverlongJobs(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,4);if err!=nil{t.Fatal(err)}
	expired:=testJob("expired_job",now.Add(-time.Hour),now.Add(-time.Second))
	if err:=spool.Put(expired,now);err==nil{t.Fatal("expired relay job accepted")}
	tooLong:=testJob("long_ttl_job",now,now.Add(MaxTTL+time.Second))
	if err:=spool.Put(tooLong,now);err==nil{t.Fatal("relay job beyond 15-minute TTL accepted")}
}

func TestSpoolIdempotencyAndDurableAckResult(t *testing.T){
	now:=time.Now().UTC();dir:=t.TempDir();spool,err:=NewSpool(dir,1<<20,4);if err!=nil{t.Fatal(err)}
	job:=testJob("ack_job",now.Add(-time.Second),now.Add(10*time.Minute))
	if err:=spool.Put(job,now);err!=nil{t.Fatal(err)}
	if err:=spool.Put(job,now);err!=nil{t.Fatalf("identical retry must be idempotent: %v",err)}
	conflict:=job;conflict.LeaseToken="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err:=spool.Put(conflict,now);err==nil{t.Fatal("same idempotency key with different lease accepted")}
	result:=Result{Outcome:"delivered",HTTPStatus:202,AcknowledgedAt:now}
	if err:=spool.SetResult(job.ID,result,now);err!=nil{t.Fatal(err)}
	if err:=spool.SetResult(job.ID,result,now);err!=nil{t.Fatalf("identical result retry must be idempotent: %v",err)}
	entries,err:=spool.List(now);if err!=nil{t.Fatal(err)}
	if len(entries)!=1||entries[0].Result==nil||entries[0].Result.HTTPStatus!=202{t.Fatalf("ack result not durable in spool: %+v",entries)}
	reopened,err:=NewSpool(dir,1<<20,4);if err!=nil{t.Fatal(err)}
	entries,err=reopened.List(now);if err!=nil||entries[0].Result==nil{t.Fatalf("result not recoverable after restart: %+v %v",entries,err)}
	if err:=reopened.Delete(job.ID);err!=nil{t.Fatal(err)}
	if _,err:=os.Stat(filepath.Join(dir,job.ID+".json"));!os.IsNotExist(err){t.Fatal("acknowledged spool entry was not deleted")}
}

func TestSpoolCleanupFailsClosedOnUnexpectedFiles(t *testing.T){
	dir:=t.TempDir();spool,err:=NewSpool(dir,1<<20,4);if err!=nil{t.Fatal(err)}
	if err:=os.WriteFile(filepath.Join(dir,"unexpected.bin"),[]byte("x"),0600);err!=nil{t.Fatal(err)}
	if err:=spool.Cleanup(time.Now());err==nil{t.Fatal("unexpected spool file must fail closed")}
}

func TestAuthenticatorBindsAccessHMACBodyAndNonce(t *testing.T){
	now:=time.Now().UTC()
	auth:=&Authenticator{HMACKey:[]byte("0123456789abcdef0123456789abcdef"),AccessClientID:"access-id",AccessClientSecret:"access-secret"}
	body:=[]byte(`{"version":1}`)
	req:=httptest.NewRequest("POST","https://ingest.blueski.top/v1/relay/jobs",nil)
	req.Header=auth.Sign("POST",req.URL.EscapedPath(),body,now,"nonce_0123456789abcdef")
	if err:=auth.Verify(req,body,now);err!=nil{t.Fatal(err)}
	if err:=auth.Verify(req,body,now);err==nil{t.Fatal("replayed nonce accepted")}
	req2:=httptest.NewRequest("POST","https://ingest.blueski.top/v1/relay/jobs",nil)
	req2.Header=auth.Sign("POST",req2.URL.EscapedPath(),body,now,"nonce_0123456789abcdeg")
	if err:=auth.Verify(req2,[]byte(`{"version":2}`),now);err==nil{t.Fatal("modified body accepted")}
	req3:=httptest.NewRequest("POST","https://ingest.blueski.top/v1/relay/jobs",nil)
	req3.Header=auth.Sign("POST",req3.URL.EscapedPath(),body,now,"nonce_0123456789abcdeh")
	req3.Header.Set("CF-Access-Client-Secret","wrong")
	if err:=auth.Verify(req3,body,now);err==nil{t.Fatal("wrong Access secret accepted")}
}

func TestAuthenticatorRejectsStaleTimestamp(t *testing.T){
	now:=time.Now().UTC()
	auth:=&Authenticator{HMACKey:[]byte("0123456789abcdef0123456789abcdef"),AccessClientID:"id",AccessClientSecret:"secret"}
	body:=[]byte("{}")
	req:=httptest.NewRequest("POST","https://ingest.blueski.top/v1/relay/jobs",nil)
	req.Header=auth.Sign("POST",req.URL.EscapedPath(),body,now.Add(-SignatureSkew-time.Second),"nonce_0123456789abcdef")
	if err:=auth.Verify(req,body,now);err==nil{t.Fatal("stale signed request accepted")}
}
