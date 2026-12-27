package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestHealth(t *testing.T) {
	s := &Server{}
	r := httptest.NewRequest("GET", "/healthz", nil)
	w := httptest.NewRecorder()
	s.health(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
	}
}

func TestValidImageDigest(t *testing.T) { if !validImageDigest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") { t.Fatal("expected valid digest") }; if validImageDigest("sha256:bad") { t.Fatal("expected invalid digest") }; if validImageDigest("sha256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") { t.Fatal("expected lowercase-only digest") } }

func TestAllowedWorkloadImage(t *testing.T) {
	const approved = "ghcr.io/trendyzima/testagram-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa, ghcr.io/trendyzima/testagram-api@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tests := []struct {
		name string
		image string
		configured string
		want bool
	}{
		{name: "exact digest approved", image: "ghcr.io/trendyzima/testagram-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", configured: approved, want: true},
		{name: "unapproved image denied", image: "ghcr.io/attacker/image@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", configured: approved, want: false},
		{name: "different digest denied", image: "ghcr.io/trendyzima/testagram-worker@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", configured: approved, want: false},
		{name: "empty policy denies all", image: "ghcr.io/trendyzima/testagram-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", configured: "", want: false},
		{name: "empty image denied", image: "", configured: approved, want: false},
		{name: "whitespace around configured entry", image: "ghcr.io/trendyzima/testagram-api@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", configured: approved, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := allowedWorkloadImage(tt.image, tt.configured); got != tt.want {
				t.Fatalf("allowedWorkloadImage() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQuotaStatusRequiresInternalBearerAndConfiguredStore(t *testing.T) {
	s := &Server{internal:"internal-secret"}
	req := httptest.NewRequest(http.MethodGet,"/v1/quota/status",nil)
	rec := httptest.NewRecorder()
	s.quotaStatus(rec,req)
	if rec.Code != http.StatusUnauthorized { t.Fatalf("unauthenticated status got %d",rec.Code) }
	req = httptest.NewRequest(http.MethodGet,"/v1/quota/status",nil)
	req.Header.Set("Authorization","Bearer internal-secret")
	rec = httptest.NewRecorder()
	s.quotaStatus(rec,req)
	if rec.Code != http.StatusServiceUnavailable { t.Fatalf("unconfigured state got %d",rec.Code) }
}

func TestQuotaStatusReturnsAggregateStateOnly(t *testing.T) {
	store := &QuotaStateStore{Path:filepath.Join(t.TempDir(),"quota.json")}
	doc := emptyQuotaState()
	now := time.Now().UTC()
	doc.Evidence[workerDailyQuotaKey] = QuotaEvidence{Resource:"workers.requests",Window:QuotaWindowDaily,Used:5,Limit:10,ObservedAt:now,WindowStart:now.Add(-time.Hour),ResetAt:now.Add(23*time.Hour),Source:"test",Exact:false}
	doc.Assessments[workerDailyQuotaKey] = QuotaAssessment{State:QuotaDegraded,Resource:"workers.requests",Window:QuotaWindowDaily,ObservedAt:now,Reason:"sampled analytics"}
	if err:=store.Save(doc);err!=nil{t.Fatal(err)}
	s:=&Server{internal:"internal-secret",quotaStore:store}
	req:=httptest.NewRequest(http.MethodGet,"/v1/quota/status",nil)
	req.Header.Set("Authorization","Bearer internal-secret")
	rec:=httptest.NewRecorder()
	s.quotaStatus(rec,req)
	if rec.Code!=http.StatusOK {t.Fatalf("status got %d: %s",rec.Code,rec.Body.String())}
	if strings.Contains(rec.Body.String(),"APIToken") || strings.Contains(rec.Body.String(),"secret") {t.Fatal("quota status must not expose credentials")}
	if !strings.Contains(rec.Body.String(),"workers.requests") {t.Fatal("aggregate quota evidence missing")}
}
