package platformclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "platform-internal-test-token-0123456789"

func TestNewRequiresPrivateHTTPOrHTTPS(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		ok        bool
	}{
		{"private service", "http://platform:8095", true},
		{"private IP", "http://10.0.0.8:8095", true},
		{"loopback test", "http://127.0.0.1:8095", true},
		{"public HTTPS", "https://platform.example.test", true},
		{"public HTTP", "http://platform.example.test", false},
		{"credentials", "http://user:pass@platform:8095", false},
		{"query", "http://platform:8095?token=x", false},
		{"path", "http://platform:8095/private", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.url, testToken, nil)
			if (err == nil) != tc.ok {
				t.Fatalf("New(%q) error = %v", tc.url, err)
			}
		})
	}
}

func TestNewRequiresLongToken(t *testing.T) {
	if _, err := New("http://platform:8095", "short", nil); err == nil {
		t.Fatal("expected short token to be rejected")
	}
}

func TestPublishEventUsesPrivateBearerAnd204(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/events" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Fatal("missing private bearer token")
		}
		if r.Header.Get("X-Request-ID") == "" {
			t.Fatal("missing request id")
		}
		var event Event
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.EventName != "mail.delivery.accepted" || event.Properties["channel"] != "native_mx" {
			t.Fatalf("unexpected event: %#v", event)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := New(server.URL, testToken, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PublishEvent(context.Background(), Event{EventName: "mail.delivery.accepted", Properties: map[string]any{"channel": "native_mx"}}); err != nil {
		t.Fatal(err)
	}
}

func TestPublishAuditRejectsMissingResourceID(t *testing.T) {
	client, err := New("http://platform:8095", testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PublishAudit(context.Background(), Audit{Action: "changed", ResourceType: "flag"}); err == nil {
		t.Fatal("expected missing resource ID to be rejected")
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	targetCalled := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalled = true; w.WriteHeader(http.StatusNoContent) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	client, err := New(source.URL, testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = client.PublishEvent(context.Background(), Event{EventName: "test.event"})
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("expected redirect rejection, got %v", err)
	}
	if targetCalled {
		t.Fatal("client followed a redirect")
	}
}
