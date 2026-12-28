package federationrelay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxMainResponseBytes = 300 << 10

type HTTPMainClient struct {
	base *url.URL
	auth *Authenticator
	client *http.Client
}

func NewHTTPMainClient(baseURL string,auth *Authenticator)(*HTTPMainClient,error){
	u,err:=url.Parse(baseURL)
	if err!=nil||u.Scheme!="https"||u.Hostname()!="api.blueski.top"||u.Port()!=""||u.Path!=""&&u.Path!="/"||u.User!=nil||u.RawQuery!=""||u.Fragment!=""{
		return nil,errors.New("federation relay Main origin must be https://api.blueski.top")
	}
	if auth==nil||len(auth.HMACKey)<32||auth.AccessClientID==""||auth.AccessClientSecret==""{
		return nil,errors.New("federation relay Main client requires dedicated Access and HMAC credentials")
	}
	return &HTTPMainClient{base:u,auth:auth,client:&http.Client{Timeout:5*time.Second,CheckRedirect:func(_ *http.Request,_ []*http.Request)error{return http.ErrUseLastResponse}}},nil
}

func relayNonce()(string,error){
	var raw [24]byte
	if _,err:=rand.Read(raw[:]);err!=nil{return "",err}
	return hex.EncodeToString(raw[:]),nil
}

func (c *HTTPMainClient) request(ctx context.Context,method,path string,body []byte)(*http.Response,error){
	nonce,err:=relayNonce();if err!=nil{return nil,err}
	u:=*c.base;u.Path=path
	req,err:=http.NewRequestWithContext(ctx,method,u.String(),bytes.NewReader(body));if err!=nil{return nil,err}
	req.Header.Set("Content-Type","application/json")
	req.Header=c.auth.Sign(method,req.URL.EscapedPath(),body,time.Now(),nonce)
	req.Header.Set("Content-Type","application/json")
	return c.client.Do(req)
}

func readMainResponse(resp *http.Response)([]byte,error){
	defer resp.Body.Close()
	raw,err:=io.ReadAll(io.LimitReader(resp.Body,maxMainResponseBytes+1))
	if err!=nil{return nil,err}
	if len(raw)>maxMainResponseBytes{return nil,errors.New("Main relay response exceeded its byte limit")}
	return raw,nil
}

func (c *HTTPMainClient) Execution(ctx context.Context,job Job)(ExecutionEnvelope,error){
	if !jobIDPattern.MatchString(job.ID){return ExecutionEnvelope{},errors.New("invalid relay job ID")}
	path:="/v1/relay/jobs/"+url.PathEscape(job.ID)+"/execution"
	resp,err:=c.request(ctx,http.MethodGet,path,nil);if err!=nil{return ExecutionEnvelope{},err}
	if resp.StatusCode==http.StatusNotFound||resp.StatusCode==http.StatusConflict{
		_,_=readMainResponse(resp);return ExecutionEnvelope{},ErrStaleLease
	}
	if resp.StatusCode!=http.StatusOK{status:=resp.StatusCode;_,_=readMainResponse(resp);return ExecutionEnvelope{},fmt.Errorf("Main execution envelope returned HTTP %d",status)}
	raw,err:=readMainResponse(resp);if err!=nil{return ExecutionEnvelope{},err}
	var envelope ExecutionEnvelope
	dec:=json.NewDecoder(bytes.NewReader(raw));dec.DisallowUnknownFields()
	if err:=dec.Decode(&envelope);err!=nil{return ExecutionEnvelope{},errors.New("Main returned an invalid execution envelope")}
	return envelope,nil
}

func (c *HTTPMainClient) Acknowledge(ctx context.Context,ack Acknowledgment)error{
	if !jobIDPattern.MatchString(ack.JobID){return errors.New("invalid relay acknowledgment job ID")}
	body,err:=json.Marshal(ack);if err!=nil{return err}
	path:="/v1/relay/jobs/"+url.PathEscape(ack.JobID)+"/ack"
	resp,err:=c.request(ctx,http.MethodPost,path,body);if err!=nil{return err}
	if resp.StatusCode==http.StatusNoContent{_,_=readMainResponse(resp);return nil}
	if resp.StatusCode==http.StatusConflict||resp.StatusCode==http.StatusNotFound{_,_=readMainResponse(resp);return ErrStaleLease}
	status:=resp.StatusCode;_,_=readMainResponse(resp)
	return fmt.Errorf("Main durable relay acknowledgment returned HTTP %d",status)
}

func (c *HTTPMainClient) String()string{return "Main federation relay client ("+strings.TrimRight(c.base.String(),"/")+")"}
