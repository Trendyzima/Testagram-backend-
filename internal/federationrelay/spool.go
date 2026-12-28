package federationrelay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	MaxTTL = 15 * time.Minute
	MaxRecords = 256
	MaxSpoolBytes int64 = 64 << 20
	MaxRecordBytes = 1 << 20
)

var (
	ErrQuotaExceeded = errors.New("federation relay spool quota exceeded")
	ErrConflict = errors.New("federation relay job conflict")
	jobIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	deliveryIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	idempotencyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,160}$`)
	leaseTokenPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type Job struct {
	Version int `json:"version"`
	ID string `json:"id"`
	DeliveryID string `json:"delivery_id"`
	ActivityID string `json:"activity_id"`
	IdempotencyKey string `json:"idempotency_key"`
	LeaseToken string `json:"lease_token"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Attempt int `json:"attempt"`
}

type Result struct {
	Outcome string `json:"outcome"`
	HTTPStatus int `json:"http_status,omitempty"`
	AcknowledgedAt time.Time `json:"acknowledged_at"`
}

type Entry struct {
	Job Job `json:"job"`
	DeliveryStarted bool `json:"delivery_started,omitempty"`
	RetryCount int `json:"retry_count,omitempty"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	Result *Result `json:"result,omitempty"`
}

type Spool struct {
	dir string
	maxBytes int64
	maxRecords int
	mu sync.Mutex
}

func NewSpool(dir string, maxBytes int64, maxRecords int) (*Spool, error) {
	if strings.TrimSpace(dir)=="" || maxBytes<MaxRecordBytes || maxBytes>MaxSpoolBytes || maxRecords<1 || maxRecords>MaxRecords {
		return nil, errors.New("invalid federation relay spool bounds")
	}
	if err:=os.MkdirAll(dir,0700);err!=nil{return nil,err}
	if err:=os.Chmod(dir,0700);err!=nil{return nil,err}
	s:=&Spool{dir:dir,maxBytes:maxBytes,maxRecords:maxRecords}
	if err:=s.Cleanup(time.Now());err!=nil{return nil,err}
	return s,nil
}

func (j Job) Validate(now time.Time) error {
	if j.Version!=1 || !jobIDPattern.MatchString(j.ID) || !deliveryIDPattern.MatchString(j.DeliveryID) ||
		!idempotencyPattern.MatchString(j.IdempotencyKey) || !leaseTokenPattern.MatchString(j.LeaseToken) || j.Attempt<0 || j.Attempt>4 {
		return errors.New("invalid federation relay job fields")
	}
	u,err:=url.Parse(j.ActivityID)
	if err!=nil || u.Scheme!="https" || u.Host=="" || u.User!=nil || u.Fragment!="" || len(j.ActivityID)>2048 {
		return errors.New("invalid federation activity ID")
	}
	if j.CreatedAt.IsZero() || j.ExpiresAt.IsZero() || !j.ExpiresAt.After(now) ||
		j.CreatedAt.After(now.Add(time.Minute)) || !j.ExpiresAt.After(j.CreatedAt) || j.ExpiresAt.After(j.CreatedAt.Add(MaxTTL)) {
		return errors.New("invalid federation relay job TTL")
	}
	return nil
}

func (s *Spool) path(id string) string { return filepath.Join(s.dir,id+".json") }

func (s *Spool) loadLocked(now time.Time) ([]Entry,int64,error) {
	entries,err:=os.ReadDir(s.dir);if err!=nil{return nil,0,err}
	out:=make([]Entry,0,len(entries));var used int64
	for _,file:=range entries{
		name:=file.Name()
		// Short-lived replay nonces share the bounded relay volume but live in
		// their own private subdirectory and are excluded from job quota counts.
		if file.IsDir() {
			if name == ".nonces" { continue }
			return nil,0,errors.New("unexpected federation relay spool directory")
		}
		if strings.HasPrefix(name,".relay-")&&strings.HasSuffix(name,".tmp"){
			if err:=os.Remove(filepath.Join(s.dir,name));err!=nil{return nil,0,err};continue
		}
		if !strings.HasSuffix(name,".json"){return nil,0,errors.New("unexpected federation relay spool file")}
		id:=strings.TrimSuffix(name,".json");if !jobIDPattern.MatchString(id){return nil,0,errors.New("invalid federation relay spool filename")}
		info,err:=file.Info();if err!=nil{return nil,0,err}
		if !info.Mode().IsRegular()||info.Size()>MaxRecordBytes{return nil,0,errors.New("invalid federation relay spool entry")}
		raw,err:=os.ReadFile(filepath.Join(s.dir,name));if err!=nil{return nil,0,err}
		var entry Entry
		if err:=json.Unmarshal(raw,&entry);err!=nil||entry.Job.ID!=id{return nil,0,errors.New("corrupt federation relay spool entry")}
		if entry.Job.ExpiresAt.IsZero()||!entry.Job.ExpiresAt.After(now){if err:=os.Remove(filepath.Join(s.dir,name));err!=nil{return nil,0,err};continue}
		if err:=entry.Job.Validate(now);err!=nil{return nil,0,errors.New("corrupt federation relay job metadata")}
		if entry.RetryCount<0||entry.RetryCount>5||(!entry.NextAttemptAt.IsZero()&&entry.NextAttemptAt.After(entry.Job.ExpiresAt)){return nil,0,errors.New("corrupt federation relay retry metadata")}
		if entry.Result!=nil && (entry.Result.Outcome!="delivered"&&entry.Result.Outcome!="retry"&&entry.Result.Outcome!="dead"&&entry.Result.Outcome!="expired"){return nil,0,errors.New("corrupt federation relay result metadata")}
		out=append(out,entry);used+=info.Size()
	}
	sort.Slice(out,func(i,j int)bool{
		if out[i].Job.CreatedAt.Equal(out[j].Job.CreatedAt){return out[i].Job.ID<out[j].Job.ID}
		return out[i].Job.CreatedAt.Before(out[j].Job.CreatedAt)
	})
	return out,used,nil
}

func (s *Spool) Cleanup(now time.Time) error {
	s.mu.Lock();defer s.mu.Unlock()
	_,_,err:=s.loadLocked(now);return err
}

func (s *Spool) Usage(now time.Time)(int64,int,error){
	s.mu.Lock();defer s.mu.Unlock()
	entries,used,err:=s.loadLocked(now);if err!=nil{return 0,0,err}
	return used,len(entries),nil
}

func (s *Spool) Put(job Job,now time.Time)error{
	if err:=job.Validate(now);err!=nil{return err}
	raw,err:=json.Marshal(Entry{Job:job});if err!=nil{return err}
	if len(raw)>MaxRecordBytes||int64(len(raw))>s.maxBytes{return errors.New("federation relay record exceeds byte limit")}
	s.mu.Lock();defer s.mu.Unlock()
	entries,used,err:=s.loadLocked(now);if err!=nil{return err}
	for _,existing:=range entries{
		if existing.Job.ID==job.ID{
			existingRaw,_:=json.Marshal(existing)
			if bytes.Equal(existingRaw,raw){return nil}
			return ErrConflict
		}
		if existing.Job.IdempotencyKey==job.IdempotencyKey && existing.Job.LeaseToken!=job.LeaseToken {
			return ErrConflict
		}
	}
	for len(entries)>=s.maxRecords || used+int64(len(raw))>s.maxBytes {
		// Never evict a job after remote delivery may have started, or while a
		// durable result is waiting for Main's D1 acknowledgment. Removing either
		// could make Main's lease expire and cause a competing direct POST. FIFO
		// eviction is limited to jobs that have not crossed the pre-send marker.
		evictIndex := -1
		for i, candidate := range entries {
			if !candidate.DeliveryStarted && candidate.Result == nil {
				evictIndex = i
				break
			}
		}
		if evictIndex < 0 { return ErrQuotaExceeded }
		oldest:=entries[evictIndex]
		entries=append(entries[:evictIndex],entries[evictIndex+1:]...)
		info,statErr:=os.Stat(s.path(oldest.Job.ID));if statErr!=nil{return statErr}
		if err:=os.Remove(s.path(oldest.Job.ID));err!=nil{return err}
		used-=info.Size()
	}
	tmp,err:=os.CreateTemp(s.dir,".relay-*.tmp");if err!=nil{return err}
	tmpName:=tmp.Name();defer os.Remove(tmpName)
	if err:=tmp.Chmod(0600);err!=nil{tmp.Close();return err}
	if _,err:=tmp.Write(raw);err!=nil{tmp.Close();return err}
	if err:=tmp.Sync();err!=nil{tmp.Close();return err}
	if err:=tmp.Close();err!=nil{return err}
	if err:=os.Link(tmpName,s.path(job.ID));err!=nil{return err}
	if dir,err:=os.Open(s.dir);err==nil{_ = dir.Sync();_ = dir.Close()}
	return nil
}

func (s *Spool) List(now time.Time)([]Entry,error){
	s.mu.Lock();defer s.mu.Unlock()
	entries,_,err:=s.loadLocked(now);return entries,err
}

func (s *Spool) SetResult(id string,result Result,now time.Time)error{
	if !jobIDPattern.MatchString(id)||result.AcknowledgedAt.IsZero()||result.AcknowledgedAt.After(now.Add(time.Minute)) ||
		(result.Outcome!="delivered"&&result.Outcome!="retry"&&result.Outcome!="dead"&&result.Outcome!="expired") ||
		(result.Outcome=="delivered"&&(result.HTTPStatus<200||result.HTTPStatus>299)) {
		return errors.New("invalid federation relay result")
	}
	s.mu.Lock();defer s.mu.Unlock()
	entries,_,err:=s.loadLocked(now);if err!=nil{return err}
	var found *Entry
	for i:=range entries{if entries[i].Job.ID==id{found=&entries[i];break}}
	if found==nil{return os.ErrNotExist}
	if found.Result!=nil{
		if *found.Result==result{return nil}
		return errors.New("federation relay result already recorded")
	}
	found.Result=&result
	return s.writeLocked(*found)
}

func (s *Spool) writeLocked(entry Entry)error{
	raw,err:=json.Marshal(entry);if err!=nil{return err}
	if len(raw)>MaxRecordBytes{return errors.New("federation relay result exceeds record limit")}
	tmp,err:=os.CreateTemp(s.dir,".relay-*.tmp");if err!=nil{return err}
	tmpName:=tmp.Name();defer os.Remove(tmpName)
	if err:=tmp.Chmod(0600);err!=nil{tmp.Close();return err}
	if _,err:=tmp.Write(raw);err!=nil{tmp.Close();return err}
	if err:=tmp.Sync();err!=nil{tmp.Close();return err}
	if err:=tmp.Close();err!=nil{return err}
	if err:=os.Rename(tmpName,s.path(entry.Job.ID));err!=nil{return err}
	if dir,err:=os.Open(s.dir);err==nil{_ = dir.Sync();_ = dir.Close()}
	return nil
}

func (s *Spool) MarkDeliveryStarted(id string)error{
	if !jobIDPattern.MatchString(id){return errors.New("invalid federation relay job ID")}
	s.mu.Lock();defer s.mu.Unlock()
	entries,_,err:=s.loadLocked(time.Now());if err!=nil{return err}
	for _,entry:=range entries{
		if entry.Job.ID==id{
			if entry.Result!=nil{return errors.New("federation relay result already recorded")}
			if entry.DeliveryStarted{return nil}
			entry.DeliveryStarted=true
			return s.writeLocked(entry)
		}
	}
	return os.ErrNotExist
}

func (s *Spool) ScheduleRetry(id string,now time.Time)error{
	if !jobIDPattern.MatchString(id){return errors.New("invalid federation relay job ID")}
	s.mu.Lock();defer s.mu.Unlock()
	entries,_,err:=s.loadLocked(now);if err!=nil{return err}
	for _,entry:=range entries{
		if entry.Job.ID!=id{continue}
		if entry.RetryCount<5{entry.RetryCount++}
		delay:=5*time.Second
		if entry.RetryCount>1{delay=time.Duration(5*(1<<(entry.RetryCount-1)))*time.Second}
		if delay>5*time.Minute{delay=5*time.Minute}
		next:=now.Add(delay)
		if entry.RetryCount>=5||next.After(entry.Job.ExpiresAt){next=entry.Job.ExpiresAt}
		entry.NextAttemptAt=next
		return s.writeLocked(entry)
	}
	return os.ErrNotExist
}

func (s *Spool) Delete(id string)error{
	if !jobIDPattern.MatchString(id){return errors.New("invalid federation relay job ID")}
	s.mu.Lock();defer s.mu.Unlock()
	err:=os.Remove(s.path(id));if errors.Is(err,os.ErrNotExist){return nil};return err
}

func (s *Spool) String()string{return fmt.Sprintf("federation relay spool (bounded, metadata-only)")}
