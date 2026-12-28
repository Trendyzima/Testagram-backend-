package federationrelay

import (
	"net"
	"testing"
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
