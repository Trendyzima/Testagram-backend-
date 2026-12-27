package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

func TestStatusEndpointRequiresBearerAndReturnsAggregateOnly(t *testing.T) {
	store := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	doc := quota.QuotaStateDocument{
		Version: 1,
		Evidence: map[string]quota.QuotaEvidence{
			"workers.requests/daily": {
				Resource: "workers.requests", Window: quota.QuotaWindowDaily,
				Used: 50, Limit: 100, ObservedAt: time.Now().UTC(),
				WindowStart: time.Now().UTC().Add(-time.Hour), ResetAt: time.Now().UTC().Add(23*time.Hour),
				Source: "test", Exact: false,
			},
		},
		Assessments: map[string]quota.QuotaAssessment{},
		Transitions: []quota.QuotaTransition{},
	}
	if err := store.Save(doc); err != nil { t.Fatal(err) }
	h := handlers(store, strings.Repeat("s", 32))
	req := httptest.NewRequest(http.MethodGet, "/v1/quota/status", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized { t.Fatalf("unauthorized status got %d", rec.Code) }
	req = httptest.NewRequest(http.MethodGet, "/v1/quota/status", nil)
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK { t.Fatalf("authorized status got %d: %s", rec.Code, rec.Body.String()) }
	if strings.Contains(rec.Body.String(), "APIToken") || strings.Contains(rec.Body.String(), "secret") { t.Fatal("status exposed credential-like fields") }
	if !strings.Contains(rec.Body.String(), "workers.requests") { t.Fatal("aggregate evidence missing") }
}

func TestReadyEndpointRequiresFreshObservation(t *testing.T) {
	store := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	h := handlers(store, strings.Repeat("s", 32))
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable { t.Fatalf("empty state should not be ready: %d", rec.Code) }
	doc := quota.QuotaStateDocument{Version: 1, Evidence: map[string]quota.QuotaEvidence{}, Assessments: map[string]quota.QuotaAssessment{}, Transitions: []quota.QuotaTransition{}}
	if err := store.Save(doc); err != nil { t.Fatal(err) }
	req = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK { t.Fatalf("fresh state should be ready: %d", rec.Code) }
}

func TestObserverListenAddressMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8790", ":8790", "192.0.2.1:8790", "127.0.0.1:8790", "[::1]:8790", "localhost:8790"} {
		got := loopbackAddress(addr)
		want := strings.HasPrefix(addr, "127.0.0.1:") || strings.HasPrefix(addr, "[::1]:") || strings.HasPrefix(addr, "localhost:")
		if got != want { t.Fatalf("loopbackAddress(%q)=%v want %v", addr, got, want) }
	}
}
