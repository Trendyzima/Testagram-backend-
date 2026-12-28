package federationrelay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServerAcceptsOnlyAuthenticatedMetadataOffers(t *testing.T){
	now:=time.Now().UTC()
	spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	auth:=&Authenticator{HMACKey:[]byte("0123456789abcdef0123456789abcdef"),AccessClientID:"access-id",AccessClientSecret:"access-secret"}
	server,err:=NewServer(spool,auth);if err!=nil{t.Fatal(err)}
	server.now=func()time.Time{return now}
	job:=testJob("offer_job",now.Add(-time.Second),now.Add(10*time.Minute))
	body,err:=json.Marshal(job);if err!=nil{t.Fatal(err)}
	req:=httptest.NewRequest(http.MethodPost,"https://ingest.blueski.top/v1/relay/jobs",bytesReader(body))
	req.Header.Set("Content-Type","application/json")
	req.Header=mergeHeaders(req.Header,auth.Sign(http.MethodPost,req.URL.EscapedPath(),body,now,"offer_nonce_0123456789"))
	rec:=httptest.NewRecorder();server.Handler().ServeHTTP(rec,req)
	if rec.Code!=http.StatusAccepted{t.Fatalf("offer status=%d body=%s",rec.Code,rec.Body.String())}
	duplicate:=httptest.NewRequest(http.MethodPost,"https://ingest.blueski.top/v1/relay/jobs",bytesReader(body))
	duplicate.Header.Set("Content-Type","application/json")
	duplicate.Header=mergeHeaders(duplicate.Header,auth.Sign(http.MethodPost,duplicate.URL.EscapedPath(),body,now,"offer_duplicate_nonce_12345"))
	duplicateRec:=httptest.NewRecorder();server.Handler().ServeHTTP(duplicateRec,duplicate)
	if duplicateRec.Code!=http.StatusOK{t.Fatalf("idempotent duplicate offer status=%d body=%s",duplicateRec.Code,duplicateRec.Body.String())}
	entries,err:=spool.List(now);if err!=nil||len(entries)!=1||entries[0].Job.ID!=job.ID{t.Fatalf("offer not durably spooled: %+v %v",entries,err)}
}

func TestServerRejectsUnsignedAndUnknownFields(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	auth:=&Authenticator{HMACKey:[]byte("0123456789abcdef0123456789abcdef"),AccessClientID:"id",AccessClientSecret:"secret"}
	server,err:=NewServer(spool,auth);if err!=nil{t.Fatal(err)};server.now=func()time.Time{return now}
	body:=[]byte(`{"version":1,"id":"unsafe","payload":"forbidden"}`)
	req:=httptest.NewRequest(http.MethodPost,"https://ingest.blueski.top/v1/relay/jobs",bytesReader(body))
	req.Header.Set("Content-Type","application/json")
	rec:=httptest.NewRecorder();server.Handler().ServeHTTP(rec,req)
	if rec.Code!=http.StatusUnauthorized{t.Fatalf("unsigned request status=%d",rec.Code)}
	req=httptest.NewRequest(http.MethodPost,"https://ingest.blueski.top/v1/relay/jobs",bytesReader(body))
	req.Header.Set("Content-Type","application/json")
	req.Header=mergeHeaders(req.Header,auth.Sign(http.MethodPost,req.URL.EscapedPath(),body,now,"unknown_field_nonce_0123"))
	rec=httptest.NewRecorder();server.Handler().ServeHTTP(rec,req)
	if rec.Code!=http.StatusBadRequest{t.Fatalf("unknown field status=%d body=%s",rec.Code,rec.Body.String())}
}

func TestServerReplayNonceSurvivesRelayProcessRestart(t *testing.T) {
	now := time.Now().UTC()
	dir := t.TempDir()
	spool, err := NewSpool(dir, 1<<20, 8)
	if err != nil { t.Fatal(err) }
	key := []byte("0123456789abcdef0123456789abcdef")
	auth := &Authenticator{HMACKey:key, AccessClientID:"id", AccessClientSecret:"secret"}
	server, err := NewServer(spool, auth)
	if err != nil { t.Fatal(err) }
	server.now = func() time.Time { return now }
	req := httptest.NewRequest(http.MethodGet, "https://ingest.blueski.top/v1/relay/healthz", nil)
	req.Header = auth.Sign(http.MethodGet, req.URL.EscapedPath(), nil, now, "restart_replay_nonce_123456")
	first := httptest.NewRecorder()
	server.Handler().ServeHTTP(first, req)
	if first.Code != http.StatusOK { t.Fatalf("first health request status=%d body=%s", first.Code, first.Body.String()) }

	// Recreate the spool and authenticator as if the VPS process restarted.
	restartedSpool, err := NewSpool(dir, 1<<20, 8)
	if err != nil { t.Fatal(err) }
	restartedAuth := &Authenticator{HMACKey:key, AccessClientID:"id", AccessClientSecret:"secret"}
	restartedServer, err := NewServer(restartedSpool, restartedAuth)
	if err != nil { t.Fatal(err) }
	restartedServer.now = func() time.Time { return now }
	replay := httptest.NewRequest(http.MethodGet, "https://ingest.blueski.top/v1/relay/healthz", nil)
	replay.Header = mergeHeaders(replay.Header, req.Header)
	second := httptest.NewRecorder()
	restartedServer.Handler().ServeHTTP(second, replay)
	if second.Code != http.StatusUnauthorized { t.Fatalf("replayed nonce after restart status=%d body=%s", second.Code, second.Body.String()) }
}

func TestServerHealthReportsOnlyAggregateCapacity(t *testing.T){
	now:=time.Now().UTC();spool,err:=NewSpool(t.TempDir(),1<<20,8);if err!=nil{t.Fatal(err)}
	auth:=&Authenticator{HMACKey:[]byte("0123456789abcdef0123456789abcdef"),AccessClientID:"id",AccessClientSecret:"secret"}
	server,err:=NewServer(spool,auth);if err!=nil{t.Fatal(err)};server.now=func()time.Time{return now}
	req:=httptest.NewRequest(http.MethodGet,"https://ingest.blueski.top/v1/relay/healthz",nil)
	req.Header=auth.Sign(http.MethodGet,req.URL.EscapedPath(),nil,now,"health_nonce_0123456789")
	rec:=httptest.NewRecorder();server.Handler().ServeHTTP(rec,req)
	if rec.Code!=http.StatusOK{t.Fatalf("health status=%d",rec.Code)}
	if got:=rec.Body.String();got==""||containsAny(got,[]string{"job_","delivery_","activity","lease_token","spool/"}){
		t.Fatalf("health leaked relay details: %s",got)
	}
}

func mergeHeaders(dst,src http.Header)http.Header{
	for key,values:=range src{dst[key]=append([]string(nil),values...)}
	return dst
}
func containsAny(value string,needles []string)bool{
	for _,needle:=range needles{if strings.Contains(value,needle){return true}}
	return false
}
