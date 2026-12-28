package federationrelay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var ErrStaleLease = errors.New("Main federation relay lease is stale")

type ExecutionEnvelope struct {
	Version int `json:"version"`
	JobID string `json:"job_id"`
	DeliveryID string `json:"delivery_id"`
	LeaseToken string `json:"lease_token"`
	Attempt int `json:"attempt"`
	InboxURL string `json:"inbox_url"`
	Method string `json:"method"`
	Headers map[string]string `json:"headers"`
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
	batch int
}

func NewWorker(spool *Spool,main MainClient,deliverer Deliverer)(*Worker,error){
	if spool==nil||main==nil||deliverer==nil{return nil,errors.New("federation relay worker requires spool, Main client and deliverer")}
	return &Worker{spool:spool,main:main,deliverer:deliverer,batch:25},nil
}

func (w *Worker) ProcessBatch(ctx context.Context)(int,error){
	now:=time.Now().UTC()
	entries,err:=w.spool.List(now);if err!=nil{return 0,err}
	processed:=0
	var firstErr error
	for i,entry:=range entries{
		if i>=w.batch{break}
		if err:=ctx.Err();err!=nil{return processed,err}
		if entry.Result!=nil{
			if err:=w.ackAndDelete(ctx,entry.Job,*entry.Result);err!=nil&&firstErr==nil{firstErr=err}
			processed++
			continue
		}
		envelope,err:=w.main.Execution(ctx,entry.Job)
		if errors.Is(err,ErrStaleLease){_ = w.spool.Delete(entry.Job.ID);processed++;continue}
		if err!=nil{if firstErr==nil{firstErr=err};continue}
		if err:=envelope.Validate(entry.Job);err!=nil{
			result:=Result{Outcome:"dead",AcknowledgedAt:time.Now().UTC()}
			if setErr:=w.spool.SetResult(entry.Job.ID,result,time.Now().UTC());setErr!=nil{if firstErr==nil{firstErr=setErr};continue}
			if ackErr:=w.ackAndDelete(ctx,entry.Job,result);ackErr!=nil&&firstErr==nil{firstErr=ackErr}
			processed++
			continue
		}
		status,deliveryErr:=w.deliverer.Deliver(ctx,envelope)
		outcome:="retry"
		if deliveryErr==nil&&status>=200&&status<300{outcome="delivered"}else if deliveryErr==nil&&(status==404||status==410||status>=400&&status<500&&status!=408&&status!=425&&status!=429){outcome="dead"}
		result:=Result{Outcome:outcome,HTTPStatus:status,AcknowledgedAt:time.Now().UTC()}
		if setErr:=w.spool.SetResult(entry.Job.ID,result,time.Now().UTC());setErr!=nil{if firstErr==nil{firstErr=setErr};continue}
		if ackErr:=w.ackAndDelete(ctx,entry.Job,result);ackErr!=nil&&firstErr==nil{firstErr=ackErr}
		processed++
	}
	return processed,firstErr
}

func (w *Worker) ackAndDelete(ctx context.Context,job Job,result Result)error{
	ack:=Acknowledgment{Version:1,JobID:job.ID,DeliveryID:job.DeliveryID,IdempotencyKey:job.IdempotencyKey,
		LeaseToken:job.LeaseToken,Outcome:result.Outcome,Attempt:job.Attempt,AcknowledgedAt:result.AcknowledgedAt,HTTPStatus:result.HTTPStatus}
	if err:=w.main.Acknowledge(ctx,ack);err!=nil{return err}
	return w.spool.Delete(job.ID)
}

func (e ExecutionEnvelope) Validate(job Job)error{
	if e.Version!=1||e.JobID!=job.ID||e.DeliveryID!=job.DeliveryID||e.LeaseToken!=job.LeaseToken||
		e.Attempt!=job.Attempt||e.Method!="POST"||len(e.Body)<2||len(e.Body)>256*1024||!json.Valid([]byte(e.Body)){
		return errors.New("invalid or stale federation execution envelope")
	}
	var activity struct{ID string `json:"id"`}
	if err:=json.Unmarshal([]byte(e.Body),&activity);err!=nil||activity.ID!=job.ActivityID{return errors.New("federation execution body does not match the leased activity")}
	if _,err:=validateInboxURL(e.InboxURL);err!=nil{return errors.New("unsafe federation relay inbox URL")}
	if e.Headers["content-type"]!="application/ld+json; profile=\"https://www.w3.org/ns/activitystreams\""||e.Headers["signature"]==""{
		return errors.New("missing ActivityPub signature headers")
	}
	for key,value:=range e.Headers{
		if key!="content-type"&&key!="date"&&key!="digest"&&key!="content-digest"&&key!="signature-input"&&key!="signature"{
			return errors.New("unexpected ActivityPub signature header")
		}
		if strings.ContainsAny(value,"\\r\\n"){return errors.New("invalid ActivityPub signature header")}
	}
	legacy:=e.Headers["date"]!=""&&e.Headers["digest"]!=""
	modern:=e.Headers["content-digest"]!=""&&e.Headers["signature-input"]!=""
	if !legacy&&!modern{return errors.New("incomplete ActivityPub signature headers")}
	return nil
}

func (w *Worker) Run(ctx context.Context){
	ticker:=time.NewTicker(2*time.Second);defer ticker.Stop()
	for{
		batchCtx,cancel:=context.WithTimeout(ctx,20*time.Second)
		_,_ = w.ProcessBatch(batchCtx)
		cancel()
		select{case <-ctx.Done():return;case <-ticker.C:}
	}
}
