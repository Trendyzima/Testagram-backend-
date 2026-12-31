package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

func accessContinuityRequest(t *testing.T, body string, now time.Time) *http.Request {
	t.Helper()
	path := "/v1/continuity/quota-signal"
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("X-Testagram-Timestamp", strconv.FormatInt(now.Unix(), 10))
	req.Header.Set("X-Testagram-Nonce", "continuity-test-nonce-0001")
	req.Header.Set("CF-Access-Client-Id", testAccessClientID)
	req.Header.Set("CF-Access-Client-Secret", testAccessClientSecret)
	return req
}

func TestAccessAuthenticatedQuotaSignalActivatesOnlyNamedD1Resource(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal, err := openJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	quotaStore := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	lifecycle := &quota.LifecycleController{Store: quotaStore, Policy: quota.QuotaPolicy{WarningFraction: .70, CriticalFraction: .90, MaxSampleAge: 20 * time.Minute}}
	body := `{"resource":"d1.rows_written","window":"daily","observed_at":` + strconv.FormatInt(now.Unix(), 10) + `}`
	req := accessContinuityRequest(t, body, now)
	recorder := httptest.NewRecorder()
	handlers(journal, testAccessClientID, testAccessClientSecret, lifecycle).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	doc, err := quotaStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Assessments["d1.rows_written/daily"].State; got != quota.QuotaTakeover {
		t.Fatalf("write state=%s", got)
	}
	if got := doc.Assessments["d1.rows_read/daily"].State; got != "" {
		t.Fatalf("read state changed unexpectedly: %s", got)
	}
}

func TestQuotaSignalRejectsUnconfiguredLifecycleAndBadAccessCredentials(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal, err := openJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	body := `{"resource":"d1.rows_read","window":"daily","observed_at":` + strconv.FormatInt(now.Unix(), 10) + `}`
	recorder := httptest.NewRecorder()
	handlers(journal, testAccessClientID, testAccessClientSecret, nil).ServeHTTP(recorder, accessContinuityRequest(t, body, now))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured status=%d", recorder.Code)
	}
	quotaStore := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	lifecycle := &quota.LifecycleController{Store: quotaStore, Policy: quota.QuotaPolicy{WarningFraction: .70, CriticalFraction: .90, MaxSampleAge: 20 * time.Minute}}
	bad := accessContinuityRequest(t, body, now)
	bad.Header.Set("CF-Access-Client-Secret", "incorrect-access-secret")
	recorder = httptest.NewRecorder()
	handlers(journal, testAccessClientID, testAccessClientSecret, lifecycle).ServeHTTP(recorder, bad)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("bad Access token status=%d", recorder.Code)
	}
}
