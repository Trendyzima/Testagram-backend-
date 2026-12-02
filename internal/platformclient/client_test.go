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
	for _, tc := range []struct{name, url string; ok bool}{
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
			if (err == nil) != tc.ok { t.Fatalf("New(%q) error = %v", tc.url, err) }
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
		if r.Method != http.MethodPost || r.URL.Path != "/v1/events" { t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path) }
		if r.Header.Get("Authorization") != "Bearer "+testToken { t.Fatal("missing private bearer token") }
		if r.Header.Get("X-Request-ID") == "" { t.Fatal("missing request id") }
		var event Event
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil { t.Fatal(err) }
		if event.IdempotencyKey != "mail-delivery:message-123" {
			t.Fatalf("unexpected event idempotency key: %q", event.IdempotencyKey)
		}
		if event.IdempotencyKey != "mail-delivery:message-123" || event.EventName != "mail.delivery.accepted" || event.Properties["channel"] != "native_mx" { t.Fatalf("unexpected event: %#v", event) }
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := New(server.URL, testToken, &http.Client{Timeout: time.Second})
	if err != nil { t.Fatal(err) }
	if err := client.PublishEvent(context.Background(), Event{IdempotencyKey:"mail-delivery:message-123", EventName:"mail.delivery.accepted", Properties:map[string]any{"channel":"native_mx"}}); err != nil { t.Fatal(err) }
}


func TestPublishEventRejectsInvalidIdempotencyKey(t *testing.T) {
	client, err := New("http://platform:8095", testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PublishEvent(context.Background(), Event{
		IdempotencyKey: "invalid idempotency key",
		EventName: "test.event",
	}); err == nil {
		t.Fatal("expected invalid idempotency key to be rejected")
	}
}

func TestSetFeatureFlagUsesVersionedPrivateContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/config/set" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Fatal("missing private bearer token")
		}
		if r.Header.Get("X-Testagram-API-Version") != "1" || r.Header.Get("X-Request-ID") == "" {
			t.Fatalf("missing version/request ID headers: %#v", r.Header)
		}
		var flag FeatureFlag
		if err := json.NewDecoder(r.Body).Decode(&flag); err != nil {
			t.Fatal(err)
		}
		if flag.Key != "feed.ranking.enabled" || !flag.Enabled || flag.Public || string(flag.Value) != `{"mode":"ranked"}` {
			t.Fatalf("unexpected feature flag payload: %#v", flag)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := New(server.URL, testToken, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetFeatureFlag(context.Background(), FeatureFlag{
		Key: "feed.ranking.enabled", Enabled: true, Public: false, Value: json.RawMessage(`{"mode":"ranked"}`),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGetPublicFeatureFlagUsesCanonicalRouteAndValidatesResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/config/feature.enabled" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Testagram-API-Version") != "1" || r.Header.Get("X-Request-ID") == "" {
			t.Fatalf("missing version/request ID headers: %#v", r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"enabled":true}`))
	}))
	defer server.Close()
	client, err := New(server.URL, testToken, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	value, err := client.GetPublicFeatureFlag(context.Background(), "feature.enabled")
	if err != nil {
		t.Fatal(err)
	}
	if string(value) != `{"enabled":true}` {
		t.Fatalf("unexpected feature flag value: %s", value)
	}
}

func TestGetPublicFeatureFlagRejectsInvalidJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not-json"))
	}))
	defer server.Close()
	client, err := New(server.URL, testToken, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetPublicFeatureFlag(context.Background(), "feature.enabled"); err == nil {
		t.Fatal("expected invalid Data Centre JSON to be rejected")
	}
}

func TestPublishEventRejectsMalformedIdempotencyKey(t *testing.T) {
	client, err := New("http://platform:8095", testToken, nil)
	if err != nil { t.Fatal(err) }
	for _, key := range []string{"contains space", strings.Repeat("x", 161)} {
		if err := client.PublishEvent(context.Background(), Event{IdempotencyKey: key, EventName: "test.event"}); err == nil {
			t.Errorf("expected malformed idempotency key %q to be rejected", key)
		}
	}
}

func TestPublishAuditUsesVersionedPrivateContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audit" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Fatal("missing private bearer token")
		}
		if r.Header.Get("X-Testagram-API-Version") != "1" || r.Header.Get("X-Request-ID") == "" {
			t.Fatalf("missing version/request ID headers: %#v", r.Header)
		}
		var audit Audit
		if err := json.NewDecoder(r.Body).Decode(&audit); err != nil {
			t.Fatal(err)
		}
		if audit.Action != "moderation.report.triaged" || audit.ResourceType != "moderation_report" || audit.ResourceID != "report-123" {
			t.Fatalf("unexpected audit payload: %#v", audit)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := New(server.URL, testToken, &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PublishAudit(context.Background(), Audit{
		Action: "moderation.report.triaged", ResourceType: "moderation_report",
		ResourceID: "report-123", Metadata: map[string]any{"decision": "remove"},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPublishAuditRejectsMissingResourceID(t *testing.T) {
	client, err := New("http://platform:8095", testToken, nil)
	if err != nil { t.Fatal(err) }
	if err := client.PublishAudit(context.Background(), Audit{Action:"changed", ResourceType:"flag"}); err == nil {
		t.Fatal("expected missing resource ID to be rejected")
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	targetCalled := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalled = true; w.WriteHeader(http.StatusNoContent) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect) }))
	defer source.Close()
	client, err := New(source.URL, testToken, nil)
	if err != nil { t.Fatal(err) }
	err = client.PublishEvent(context.Background(), Event{EventName:"test.event"})
	if err == nil || !strings.Contains(err.Error(), "307") { t.Fatalf("expected redirect rejection, got %v", err) }
	if targetCalled { t.Fatal("client followed a redirect") }
}
