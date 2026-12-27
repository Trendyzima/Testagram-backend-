package quota

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCloudflareWorkerUsagePreservesSamplingAndAuth(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" || r.Method != http.MethodPost { t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path) }
		if r.Header.Get("Authorization") != "Bearer read-only-test-token" { t.Fatal("missing bearer token") }
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil { t.Fatal(err) }
		if !strings.Contains(body["query"].(string), "workersInvocationsAdaptive") { t.Fatal("expected Workers Analytics query") }
		_, _ = w.Write([]byte(`{"success":true,"data":{"viewer":{"accounts":[{"workersInvocationsAdaptive":[{"sum":{"requests":1200,"errors":4,"cpuTimeUs":900000},"avg":{"sampleInterval":10}}]}]}}}`))
	}))
	defer server.Close()
	client := CloudflareQuotaClient{AccountID:"0123456789abcdef0123456789abcdef",APIToken:"read-only-test-token",BaseURL:server.URL,HTTP:server.Client()}
	got, err := client.FetchWorkerUsage(context.Background(),"blueski-api",now.Add(-time.Hour),now)
	if err != nil { t.Fatal(err) }
	if got.Requests != 1200 || got.Errors != 4 || got.CPUTimeUS != 900000 { t.Fatalf("unexpected metrics: %#v", got) }
	if got.Exact || got.SampleInterval != 10 { t.Fatalf("adaptive sample must remain estimated: %#v", got) }
}

func TestCloudflareWorkerUsageMarksUnsampledDataExact(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":{"viewer":{"accounts":[{"workersInvocationsAdaptive":[{"sum":{"requests":10,"errors":0,"cpuTimeUs":500},"avg":{"sampleInterval":1}}]}]}}}`))
	}))
	defer server.Close()
	client := CloudflareQuotaClient{AccountID:"0123456789abcdef0123456789abcdef",APIToken:"token",BaseURL:server.URL,HTTP:server.Client()}
	got, err := client.FetchWorkerUsage(context.Background(),"blueski-api",time.Now().Add(-time.Minute),time.Now())
	if err != nil { t.Fatal(err) }
	if !got.Exact { t.Fatal("sample interval 1 should be exact") }
}

func TestCloudflareBillableUsageDailySnapshotAndRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/accounts/0123456789abcdef0123456789abcdef/billable/usage" { t.Fatalf("unexpected path %s", r.URL.Path) }
		if r.URL.Query().Get("from") != "2026-12-01" || r.URL.Query().Get("to") != "2026-12-27" { t.Fatalf("unexpected dates %s", r.URL.RawQuery) }
		if r.Header.Get("Authorization") != "Bearer billing-read-token" { t.Fatal("missing bearer token") }
		_, _ = w.Write([]byte(`{"success":true,"result":[{"ServiceName":"Workers Standard","ConsumedQuantity":12345}]}`))
	}))
	defer server.Close()
	client := CloudflareQuotaClient{AccountID:"0123456789abcdef0123456789abcdef",APIToken:"billing-read-token",BaseURL:server.URL,HTTP:server.Client()}
	from := time.Date(2026,12,1,0,0,0,0,time.UTC)
	to := time.Date(2026,12,27,0,0,0,0,time.UTC)
	got, err := client.FetchBillableUsage(context.Background(),from,to)
	if err != nil { t.Fatal(err) }
	if len(got) != 1 { t.Fatalf("records=%d",len(got)) }
}

func TestCloudflareQuotaClientRejectsUnsafeConfigurationAndWindows(t *testing.T) {
	client := CloudflareQuotaClient{AccountID:"bad",APIToken:"token"}
	if _, err := client.FetchWorkerUsage(context.Background(),"blueski-api",time.Now().Add(-time.Hour),time.Now()); err == nil { t.Fatal("invalid account id accepted") }
	client.AccountID = "0123456789abcdef0123456789abcdef"
	if _, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-32*24*time.Hour),time.Now()); err == nil { t.Fatal("range over 31 days accepted") }
	client.BaseURL = "http://untrusted.example"
	if _, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-24*time.Hour),time.Now()); err == nil { t.Fatal("non-TLS API endpoint accepted") }
	client.BaseURL = "https://untrusted.example"
	if _, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-24*time.Hour),time.Now()); err == nil { t.Fatal("non-Cloudflare HTTPS host accepted") }
	client.BaseURL = "https://api.cloudflare.com:444"
	if _, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-24*time.Hour),time.Now()); err == nil { t.Fatal("non-standard Cloudflare API port accepted") }
	client.BaseURL = "https://api.cloudflare.com/client/v4?redirect=https://attacker.example"
	if _, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-24*time.Hour),time.Now()); err == nil { t.Fatal("query-bearing API base URL accepted") }
}

func TestCloudflareQuotaClientRejectsProviderErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"denied"}]}`))
	}))
	defer server.Close()
	client := CloudflareQuotaClient{AccountID:"0123456789abcdef0123456789abcdef",APIToken:"token",BaseURL:server.URL}
	// Local test HTTP is permitted only through an explicit test client and URL.
	client.HTTP = server.Client()
	_, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-time.Hour),time.Now())
	if err == nil { t.Fatal("provider error must not be treated as empty usage") }
}

func TestCloudflareQuotaClientDoesNotFollowRedirects(t *testing.T) {
	redirectHit := false
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/collect" {
			redirectHit = true
			return
		}
		http.Redirect(w, r, server.URL+"/collect", http.StatusFound)
	}))
	defer server.Close()
	client := CloudflareQuotaClient{AccountID:"0123456789abcdef0123456789abcdef",APIToken:"read-only-token",BaseURL:server.URL,HTTP:server.Client()}
	_, err := client.FetchBillableUsage(context.Background(),time.Now().Add(-time.Hour),time.Now())
	if err == nil { t.Fatal("redirect must not be followed") }
	if redirectHit { t.Fatal("Cloudflare API redirect target was requested") }
}
