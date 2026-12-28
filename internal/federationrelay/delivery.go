package federationrelay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type HTTPDeliverer struct {
	client *http.Client
}

func NewHTTPDeliverer()*HTTPDeliverer{
	resolver:=net.DefaultResolver
	dialer:=&net.Dialer{Timeout:5*time.Second,KeepAlive:30*time.Second}
	transport:=&http.Transport{
		Proxy:nil,
		DialContext:func(ctx context.Context,network,address string)(net.Conn,error){
			host,port,err:=net.SplitHostPort(address);if err!=nil{return nil,err}
			if port!="443"{return nil,errors.New("federation relay permits HTTPS port 443 only")}
			host=strings.TrimSuffix(strings.ToLower(host),".")
			if ip:=net.ParseIP(host);ip!=nil{
				if !isPublicIP(ip){return nil,errors.New("federation relay destination is not public")}
				return dialer.DialContext(ctx,network,net.JoinHostPort(ip.String(),port))
			}
			ips,err:=resolver.LookupIPAddr(ctx,host);if err!=nil||len(ips)==0{return nil,errors.New("federation relay destination resolution failed")}
			for _,candidate:=range ips{if !isPublicIP(candidate.IP){return nil,errors.New("federation relay destination resolved to a non-public address")}}
			var lastErr error
			for _,candidate:=range ips{
				conn,dialErr:=dialer.DialContext(ctx,network,net.JoinHostPort(candidate.IP.String(),port))
				if dialErr==nil{return conn,nil}
				lastErr=dialErr
			}
			return nil,lastErr
		},
		TLSHandshakeTimeout:5*time.Second,
		ResponseHeaderTimeout:10*time.Second,
		IdleConnTimeout:30*time.Second,
		MaxIdleConns:8,
		MaxIdleConnsPerHost:2,
	}
	return &HTTPDeliverer{client:&http.Client{Transport:transport,Timeout:15*time.Second,CheckRedirect:func(_ *http.Request,_ []*http.Request)error{return http.ErrUseLastResponse}}}
}

func validateInboxURL(value string)(*url.URL,error){
	u,err:=url.ParseRequestURI(value)
	if err!=nil||u.Scheme!="https"||u.Host==""||u.User!=nil||u.Fragment!=""{return nil,errors.New("invalid federation inbox URL")}
	port:=u.Port()
	if port!=""&&port!="443"{return nil,errors.New("unsafe federation inbox port")}
	host:=strings.TrimSuffix(strings.ToLower(u.Hostname()),".")
	if host==""||strings.Contains(host,"%")||host=="localhost"||strings.HasSuffix(host,".localhost")||strings.HasSuffix(host,".local")||
		strings.HasSuffix(host,".internal")||strings.HasSuffix(host,".test")||strings.HasSuffix(host,".invalid")||strings.HasSuffix(host,".onion"){
		return nil,errors.New("unsafe federation inbox hostname")
	}
	if ip:=net.ParseIP(host);ip!=nil&&!isPublicIP(ip){return nil,errors.New("federation inbox IP is not public")}
	if port=="443"{u.Host=net.JoinHostPort(host,port)}else if strings.Contains(host,":"){u.Host="["+host+"]"}else{u.Host=host}
	return u,nil
}

func isPublicIP(ip net.IP)bool{
	if ip==nil{return false}
	if v4:=ip.To4();v4!=nil{ip=v4}
	if !ip.IsGlobalUnicast()||ip.IsPrivate()||ip.IsLoopback()||ip.IsLinkLocalUnicast()||
		ip.IsLinkLocalMulticast()||ip.IsMulticast()||ip.IsUnspecified(){return false}
	blocked:=[]string{
		"0.0.0.0/8","100.64.0.0/10","192.0.0.0/24","192.0.2.0/24",
		"198.18.0.0/15","198.51.100.0/24","203.0.113.0/24","240.0.0.0/4",
		"2001:db8::/32","2001::/23",
	}
	for _,cidr:=range blocked{
		_,network,err:=net.ParseCIDR(cidr);if err==nil&&network.Contains(ip){return false}
	}
	return true
}

func (d *HTTPDeliverer) Deliver(ctx context.Context, envelope ExecutionEnvelope) (int, error) {
	if d == nil || d.client == nil {
		return 0, errors.New("federation relay HTTP deliverer is not configured")
	}
	if envelope.LeaseExpiresAt.IsZero() || !envelope.LeaseExpiresAt.After(time.Now().UTC().Add(25*time.Second)) {
		return 0, ErrLeaseExpiring
	}
	u, err := validateInboxURL(envelope.InboxURL)
	if err != nil {
		return 0, err
	}
	if envelope.Method != "POST" || len(envelope.Body) < 2 || len(envelope.Body) > 256*1024 {
		return 0, errors.New("invalid ActivityPub relay request")
	}
	deliveryCtx, cancel := context.WithDeadline(ctx, envelope.LeaseExpiresAt)
	defer cancel()
	status, err := d.post(deliveryCtx, u, envelope.Body, envelope.Headers)
	if err != nil {
		return 0, err
	}
	if (status == http.StatusBadRequest || status == http.StatusUnauthorized) && len(envelope.FallbackHeaders) > 0 {
		return d.post(deliveryCtx, u, envelope.Body, envelope.FallbackHeaders)
	}
	return status, nil
}

func (d *HTTPDeliverer) post(ctx context.Context, inbox *url.URL, body string, headers map[string]string) (int, error) {
	if !validActivityPubHeaders(headers) {
		return 0, errors.New("invalid ActivityPub signature headers")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, inbox.String(), bytes.NewBufferString(body))
	if err != nil {
		return 0, err
	}
	for key, value := range headers {
		switch key {
		case "content-type":
			req.Header.Set("Content-Type", value)
		case "date":
			req.Header.Set("Date", value)
		case "digest":
			req.Header.Set("Digest", value)
		case "content-digest":
			req.Header.Set("Content-Digest", value)
		case "signature-input":
			req.Header.Set("Signature-Input", value)
		case "signature":
			req.Header.Set("Signature", value)
		default:
			return 0, errors.New("unexpected ActivityPub request header")
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}
