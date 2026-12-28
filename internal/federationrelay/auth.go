package federationrelay

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const SignatureSkew = 5*time.Minute
const MaxRememberedNonces = 4096

type Authenticator struct {
	HMACKey []byte
	NonceDir string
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
	if a.NonceDir != "" {
		return a.consumePersistentNonce(nonce, now)
	}
	if a.nonces==nil{a.nonces=make(map[string]time.Time)}
	for key,expiry:=range a.nonces{if !expiry.After(now){delete(a.nonces,key)}}
	if _,exists:=a.nonces[nonce];exists{return errors.New("federation relay nonce replayed")}
	if len(a.nonces)>=MaxRememberedNonces{return errors.New("federation relay replay cache full")}
	a.nonces[nonce]=now.Add(SignatureSkew)
	return nil
}

func (a *Authenticator) consumePersistentNonce(nonce string, now time.Time) error {
	if err := os.MkdirAll(a.NonceDir, 0700); err != nil { return err }
	if err := os.Chmod(a.NonceDir, 0700); err != nil { return err }
	entries, err := os.ReadDir(a.NonceDir)
	if err != nil { return err }
	active := 0
	for _, entry := range entries {
		if entry.IsDir() || len(entry.Name()) != len(".nonce-")+64 || !strings.HasPrefix(entry.Name(), ".nonce-") {
			return errors.New("invalid federation relay replay ledger entry")
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() { return errors.New("invalid federation relay replay ledger file") }
		value, err := os.ReadFile(filepath.Join(a.NonceDir, entry.Name()))
		if err != nil { return err }
		expiryUnix, err := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64)
		if err != nil { return errors.New("corrupt federation relay replay ledger entry") }
		if !time.Unix(expiryUnix, 0).After(now) {
			if err := os.Remove(filepath.Join(a.NonceDir, entry.Name())); err != nil { return err }
			continue
		}
		active++
	}
	if active >= MaxRememberedNonces { return errors.New("federation relay replay cache full") }
	sum := sha256.Sum256([]byte(nonce))
	path := filepath.Join(a.NonceDir, ".nonce-"+hex.EncodeToString(sum[:]))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) { return errors.New("federation relay nonce replayed") }
	if err != nil { return err }
	ok := false
	defer func() { _ = file.Close(); if !ok { _ = os.Remove(path) } }()
	if _, err := file.WriteString(strconv.FormatInt(now.Add(SignatureSkew).Unix(), 10)); err != nil { return err }
	if err := file.Sync(); err != nil { return err }
	if err := file.Close(); err != nil { return err }
	dir, err := os.Open(a.NonceDir)
	if err != nil { return err }
	err = dir.Sync()
	_ = dir.Close()
	if err != nil { return err }
	ok = true
	return nil
}
