package federationrelay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const maxOfferBytes = 16 << 10

var errBodyTooLarge = errors.New("federation relay request body too large")

type Server struct {
	spool *Spool
	auth *Authenticator
	now func()time.Time
}

func NewServer(spool *Spool,auth *Authenticator)(*Server,error){
	if spool==nil||auth==nil||len(auth.HMACKey)<32||auth.AccessClientID==""||auth.AccessClientSecret==""{
		return nil,errors.New("federation relay server requires bounded spool and dedicated Access/HMAC credentials")
	}
	if auth.NonceDir == "" { auth.NonceDir = filepath.Join(spool.dir, ".nonces") }
	if err := os.MkdirAll(auth.NonceDir, 0700); err != nil { return nil, err }
	if err := os.Chmod(auth.NonceDir, 0700); err != nil { return nil, err }
	return &Server{spool:spool,auth:auth,now:time.Now},nil
}

func (s *Server) Handler()http.Handler{
	mux:=http.NewServeMux()
	mux.HandleFunc("/v1/relay/healthz",s.handleHealth)
	mux.HandleFunc("/v1/relay/jobs",s.handleOffer)
	return mux
}

func relayJSON(w http.ResponseWriter,status int,value any){
	w.Header().Set("Content-Type","application/json")
	w.Header().Set("Cache-Control","no-store")
	w.Header().Set("X-Content-Type-Options","nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func readBoundedBody(r *http.Request,max int64)([]byte,error){
	body,err:=io.ReadAll(io.LimitReader(r.Body,max+1))
	if err!=nil{return nil,err}
	if int64(len(body))>max{return nil,errBodyTooLarge}
	return body,nil
}

func (s *Server) handleHealth(w http.ResponseWriter,r *http.Request){
	if r.Method!=http.MethodGet{http.Error(w,"method not allowed",http.StatusMethodNotAllowed);return}
	body,err:=readBoundedBody(r,0)
	if err!=nil{http.Error(w,"invalid health request",http.StatusBadRequest);return}
	if len(body)!=0||s.auth.Verify(r,body,s.now())!=nil{http.Error(w,"unauthorized",http.StatusUnauthorized);return}
	bytes,records,err:=s.spool.Usage(s.now())
	if err!=nil{relayJSON(w,http.StatusServiceUnavailable,map[string]any{"ok":false});return}
	relayJSON(w,http.StatusOK,map[string]any{"ok":true,"capacity":map[string]any{
		"records_available":s.spool.maxRecords-records,"bytes_available":s.spool.maxBytes-bytes,
	}})
}

func (s *Server) handleOffer(w http.ResponseWriter,r *http.Request){
	if r.Method!=http.MethodPost{http.Error(w,"method not allowed",http.StatusMethodNotAllowed);return}
	if r.URL.Path!="/v1/relay/jobs"{http.NotFound(w,r);return}
	if r.Header.Get("Content-Type")!="application/json"{http.Error(w,"unsupported content type",http.StatusUnsupportedMediaType);return}
	body,err:=readBoundedBody(r,maxOfferBytes)
	if errors.Is(err,errBodyTooLarge){http.Error(w,"request too large",http.StatusRequestEntityTooLarge);return}
	if err!=nil{http.Error(w,"invalid request body",http.StatusBadRequest);return}
	if err:=s.auth.Verify(r,body,s.now());err!=nil{http.Error(w,"unauthorized",http.StatusUnauthorized);return}
	dec:=json.NewDecoder(bytesReader(body));dec.DisallowUnknownFields()
	var job Job
	if err:=dec.Decode(&job);err!=nil{http.Error(w,"invalid relay job",http.StatusBadRequest);return}
	var extra any
	if err:=dec.Decode(&extra);err!=io.EOF{http.Error(w,"invalid relay job document",http.StatusBadRequest);return}
	now:=s.now()
	if err:=job.Validate(now);err!=nil{http.Error(w,"invalid relay job",http.StatusBadRequest);return}
	if existing,err:=s.spool.List(now);err!=nil{relayJSON(w,http.StatusServiceUnavailable,map[string]any{"accepted":false,"error":"relay spool unavailable"});return}else{for _,entry:=range existing{if entry.Job.ID==job.ID&&entry.Job==job{relayJSON(w,http.StatusOK,map[string]any{"accepted":true,"job_id":job.ID,"expires_at":job.ExpiresAt});return}}}
	if err:=s.spool.Put(job,now);err!=nil{
		switch {
		case errors.Is(err,ErrQuotaExceeded):
			http.Error(w,"relay spool quota reached",http.StatusTooManyRequests)
		case errors.Is(err,ErrConflict):
			relayJSON(w,http.StatusConflict,map[string]any{"accepted":false,"error":"relay job conflicts with an existing lease"})
		default:
			relayJSON(w,http.StatusServiceUnavailable,map[string]any{"accepted":false,"error":"relay spool unavailable"})
		}
		return
	}
	relayJSON(w,http.StatusAccepted,map[string]any{"accepted":true,"job_id":job.ID,"expires_at":job.ExpiresAt})
}

func bytesReader(body []byte)io.Reader{return &byteReader{body:body}}
type byteReader struct{body []byte;offset int}
func (r *byteReader)Read(p []byte)(int,error){
	if r.offset>=len(r.body){return 0,io.EOF}
	n:=copy(p,r.body[r.offset:]);r.offset+=n;return n,nil
}
