package federationrelay

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestValidateInboxURLRejectsPrivateAndReservedDestinations(t *testing.T){
	for _,value:=range []string{
		"http://social.example/inbox",
		"https://127.0.0.1/inbox",
		"https://10.0.0.1/inbox",
		"https://192.0.2.10/inbox",
		"https://localhost./inbox",
		"https://internal.local/inbox",
		"https://user:pass@social.example/inbox",
		"https://social.example:8443/inbox",
	}{
		if _,err:=validateInboxURL(value);err==nil{t.Fatalf("unsafe inbox URL accepted: %s",value)}
	}
}

func TestValidateInboxURLCanonicalizesHTTPSHost(t *testing.T){
	u,err:=validateInboxURL("https://SOCIAL.EXAMPLE./users/alice/inbox")
	if err!=nil{t.Fatal(err)}
	if u.Host!="social.example"{t.Fatalf("host was not canonicalized: %s",u.Host)}
}

func TestPublicIPFilterBlocksPrivateSpecialAndDocumentationRanges(t *testing.T){
	for _,value:=range []string{"127.0.0.1","10.0.0.1","100.64.0.1","192.0.2.1","198.18.0.1","203.0.113.1","2001:db8::1"}{
		if isPublicIP(net.ParseIP(value)){t.Fatalf("non-public IP accepted: %s",value)}
	}
	for _,value:=range []string{"8.8.8.8","1.1.1.1","2606:4700:4700::1111"}{
		if !isPublicIP(net.ParseIP(value)){t.Fatalf("public IP rejected: %s",value)}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)
func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestHTTPDelivererFallsBackToRFC9421AfterLegacy401(t *testing.T) {
	calls := 0
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 && request.Header.Get("Digest") == "" {
			t.Fatal("first ActivityPub request must use the legacy digest signature")
		}
		if calls == 2 && request.Header.Get("Signature-Input") == "" {
			t.Fatal("fallback ActivityPub request must use RFC9421 headers")
		}
		status := http.StatusUnauthorized
		if calls == 2 {
			status = http.StatusAccepted
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	deliverer := &HTTPDeliverer{client: &http.Client{Transport: transport}}
	envelope := ExecutionEnvelope{
		LeaseExpiresAt: time.Now().UTC().Add(90 * time.Second),
		Method: "POST",
		InboxURL: "https://social.example/inbox",
		Body: `{"id":"https://api.blueski.top/ap/activities/fallback","type":"Create"}`,
		Headers: map[string]string{
			"content-type": `application/ld+json; profile="https://www.w3.org/ns/activitystreams"`,
			"date": "Mon, 28 Dec 2026 12:00:00 GMT",
			"digest": "SHA-256=abc",
			"signature": "keyId=\"https://api.blueski.top/ap/actors/1#main-key\",signature=\"legacy\"",
		},
		FallbackHeaders: map[string]string{
			"content-type": `application/ld+json; profile="https://www.w3.org/ns/activitystreams"`,
			"content-digest": "sha-256=:abc:",
			"signature-input": "sig1=(\"@method\" \"@target-uri\");created=1",
			"signature": "sig1=:modern:",
		},
	}
	status, err := deliverer.Deliver(context.Background(), envelope)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusAccepted || calls != 2 {
		t.Fatalf("fallback result status=%d calls=%d", status, calls)
	}
}
