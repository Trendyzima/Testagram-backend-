package federationrelay

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const SignatureSkew = 5*time.Minute
const MaxRememberedNonces = 4096

type Authenticator struct {
	HMACKey []byte
	AccessClientID string
	AccessClientSecret string
	mu sync.Mutex
	nonces map[string]time.Time
}

func digestHex(body []byte)string{
	sum:=sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func signature(key []byte,method,path,timestamp,nonce string,body []byte)string{
	canonical:=strings.Join([]string{strings.ToUpper(method),path,timestamp,nonce,digestHex(body)},"\n")
	mac:=hmac.New(sha256.New,key)
	_,_=mac.Write([]byte(canonical))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *Authenticator) Sign(method,path string,body []byte,now time.Time,nonce string)http.Header{
	ts:=strconv.FormatInt(now.Unix(),10)
	h:=make(http.Header)
	h.Set("X-Testagram-Timestamp",ts)
	h.Set("X-Testagram-Nonce",nonce)
	h.Set("X-Testagram-Signature",signature(a.HMACKey,method,path,ts,nonce,body))
	h.Set("CF-Access-Client-Id",a.AccessClientID)
	h.Set("CF-Access-Client-Secret",a.AccessClientSecret)
	return h
}

func secureEqual(a,b string)bool{return hmac.Equal([]byte(a),[]byte(b))}

func (a *Authenticator) Verify(r *http.Request,body []byte,now time.Time)error{
	if len(a.HMACKey)<32||a.AccessClientID==""||a.AccessClientSecret==""{
		return errors.New("federation relay authentication is not configured")
	}
	if !secureEqual(r.Header.Get("CF-Access-Client-Id"),a.AccessClientID)||
		!secureEqual(r.Header.Get("CF-Access-Client-Secret"),a.AccessClientSecret){
		return errors.New("federation relay Access credentials rejected")
	}
	ts:=r.Header.Get("X-Testagram-Timestamp")
	nonce:=r.Header.Get("X-Testagram-Nonce")
	sig:=r.Header.Get("X-Testagram-Signature")
	unix,err:=strconv.ParseInt(ts,10,64)
	if err!=nil||len(nonce)<16||len(nonce)>128||len(sig)!=64{
		return errors.New("invalid federation relay signature headers")
	}
	for _,ch:=range nonce{
		if !(ch>='a'&&ch<='z'||ch>='A'&&ch<='Z'||ch>='0'&&ch<='9'||ch=='_'||ch=='-'){
			return errors.New("invalid federation relay nonce")
		}
	}
	requestTime:=time.Unix(unix,0)
	if requestTime.Before(now.Add(-SignatureSkew))||requestTime.After(now.Add(SignatureSkew)){
		return errors.New("federation relay signature timestamp outside allowed skew")
	}
	expected,err:=hex.DecodeString(signature(a.HMACKey,r.Method,r.URL.EscapedPath(),ts,nonce,body))
	actual,decodeErr:=hex.DecodeString(sig)
	if err!=nil||decodeErr!=nil||!hmac.Equal(expected,actual){
		return errors.New("federation relay HMAC rejected")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.nonces==nil{a.nonces=make(map[string]time.Time)}
	for key,expiry:=range a.nonces{if !expiry.After(now){delete(a.nonces,key)}}
	if _,exists:=a.nonces[nonce];exists{return errors.New("federation relay nonce replayed")}
	if len(a.nonces)>=MaxRememberedNonces{return errors.New("federation relay replay cache full")}
	a.nonces[nonce]=now.Add(SignatureSkew)
	return nil
}
