package quota

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"
)

type fakeWorkerUsageFetcher struct {
	usage CloudflareWorkerUsage
	err error
	calls int
}

func (f *fakeWorkerUsageFetcher) FetchWorkerUsage(_ context.Context, script string, from, to time.Time) (CloudflareWorkerUsage, error) {
	f.calls++
	if script != "blueski-api" || from.Hour()!=0 || from.Minute()!=0 || to.Before(from) {
		return CloudflareWorkerUsage{}, errors.New("unexpected analytics query")
	}
	return f.usage, f.err
}

func TestQuotaObserverStoresAdvisoryAggregateAndTransitions(t *testing.T) {
	now := time.Date(2026,12,27,12,0,0,0,time.UTC)
	fetcher := &fakeWorkerUsageFetcher{usage:CloudflareWorkerUsage{
		Requests:80000, SampleInterval:10, Exact:false,
		From:now.Add(-time.Hour), To:now, Source:"cloudflare.graphql.workersInvocationsAdaptive",
	}}
	store := &QuotaStateStore{Path:filepath.Join(t.TempDir(),"state","quota.json")}
	observer := &QuotaObserver{
		Client:fetcher,Store:store,ScriptName:"blueski-api",DailyLimit:100000,
		Policy:QuotaPolicy{WarningFraction:0.7,CriticalFraction:0.9,MaxSampleAge:20*time.Minute},
		Now:func()time.Time{return now},
	}
	if err:=observer.ObserveOnce(context.Background());err!=nil{t.Fatal(err)}
	doc,err:=store.Load();if err!=nil{t.Fatal(err)}
	e:=doc.Evidence[workerDailyQuotaKey]
	if e.Used!=80000 || e.Limit!=100000 || e.Exact || e.AuthoritativeForLimit || e.HardLimitSignal {
		t.Fatalf("analytics evidence must remain advisory: %#v",e)
	}
	if doc.Assessments[workerDailyQuotaKey].State!=QuotaDegraded || len(doc.Transitions)!=1 {
		t.Fatalf("expected degraded advisory state and one transition: %#v",doc)
	}
	if err:=observer.ObserveOnce(context.Background());err!=nil{t.Fatal(err)}
	doc,err=store.Load();if err!=nil{t.Fatal(err)}
	if len(doc.Transitions)!=1 {t.Fatalf("same-state observation must not create duplicate transitions: %d",len(doc.Transitions))}
}

func TestQuotaObserverNeverTreatsAnalyticsAsHardLimitAuthority(t *testing.T) {
	now:=time.Date(2026,12,27,12,0,0,0,time.UTC)
	fetcher:=&fakeWorkerUsageFetcher{usage:CloudflareWorkerUsage{Requests:100000,SampleInterval:1,Exact:true,From:now.Add(-time.Hour),To:now,Source:"analytics"}}
	store:=&QuotaStateStore{Path:filepath.Join(t.TempDir(),"quota.json")}
	observer:=&QuotaObserver{Client:fetcher,Store:store,ScriptName:"blueski-api",DailyLimit:100000,
		Policy:QuotaPolicy{WarningFraction:0.7,CriticalFraction:0.9,MaxSampleAge:20*time.Minute},Now:func()time.Time{return now}}
	if err:=observer.ObserveOnce(context.Background());err!=nil{t.Fatal(err)}
	doc,err:=store.Load();if err!=nil{t.Fatal(err)}
	if doc.Assessments[workerDailyQuotaKey].State==QuotaTakeover {t.Fatal("analytics alone must never trigger takeover")}
}

func TestQuotaObserverRejectsBadTelemetryAndDoesNotOverwriteState(t *testing.T) {
	now:=time.Date(2026,12,27,12,0,0,0,time.UTC)
	fetcher:=&fakeWorkerUsageFetcher{usage:CloudflareWorkerUsage{Requests:-1,SampleInterval:1,Exact:true,From:now.Add(-time.Hour),To:now,Source:"analytics"}}
	store:=&QuotaStateStore{Path:filepath.Join(t.TempDir(),"quota.json")}
	observer:=&QuotaObserver{Client:fetcher,Store:store,ScriptName:"blueski-api",Policy:QuotaPolicy{WarningFraction:0.7,CriticalFraction:0.9,MaxSampleAge:20*time.Minute},Now:func()time.Time{return now}}
	if err:=observer.ObserveOnce(context.Background());err==nil{t.Fatal("negative usage must be rejected")}
	doc,err:=store.Load();if err!=nil{t.Fatal(err)}
	if len(doc.Evidence)!=0 {t.Fatal("invalid telemetry must not be persisted")}
}

func TestQuotaObserverRejectsNonFiniteSamplingMetadata(t *testing.T) {
	now:=time.Date(2026,12,27,12,0,0,0,time.UTC)
	for _, interval:=range []float64{0, -1, math.NaN(), math.Inf(1)} {
		fetcher:=&fakeWorkerUsageFetcher{usage:CloudflareWorkerUsage{Requests:10,SampleInterval:interval,Exact:false,From:now.Add(-time.Hour),To:now,Source:"analytics"}}
		store:=&QuotaStateStore{Path:filepath.Join(t.TempDir(),"quota.json")}
		observer:=&QuotaObserver{Client:fetcher,Store:store,ScriptName:"blueski-api",DailyLimit:100,
			Policy:QuotaPolicy{WarningFraction:0.7,CriticalFraction:0.9,MaxSampleAge:20*time.Minute},Now:func()time.Time{return now}}
		if err:=observer.ObserveOnce(context.Background());err==nil {t.Fatalf("sample interval %v must be rejected",interval)}
	}
}
