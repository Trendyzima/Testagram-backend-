package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

func signedContinuityRequest(t *testing.T, secret, body string, now time.Time) *http.Request {
	t.Helper()
	path := "/v1/continuity/quota-signal"
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	ts := strconv.FormatInt(now.Unix(), 10)
	nonce := "continuity-test-nonce-0001"
	digest := sha256.Sum256([]byte(body))
	canonical := strings.Join([]string{http.MethodPost, path, ts, nonce, hex.EncodeToString(digest[:])}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	req.Header.Set("X-Testagram-Timestamp", ts)
	req.Header.Set("X-Testagram-Nonce", nonce)
	req.Header.Set("X-Testagram-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req
}

func TestSignedQuotaSignalActivatesOnlyNamedD1Resource(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal, err := openJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	quotaStore := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	lifecycle := &quota.LifecycleController{Store: quotaStore, Policy: quota.QuotaPolicy{WarningFraction: .70, CriticalFraction: .90, MaxSampleAge: 20 * time.Minute}}
	secret := strings.Repeat("k", 32)
	body := `{"resource":"d1.rows_written","window":"daily","observed_at":` + strconv.FormatInt(now.Unix(), 10) + `}`
	req := signedContinuityRequest(t, secret, body, now)
	recorder := httptest.NewRecorder()
	handlers(journal, secret, lifecycle).ServeHTTP(recorder, req)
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

func TestQuotaSignalRejectsUnconfiguredLifecycleAndBadSignature(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	journal, err := openJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	secret := strings.Repeat("k", 32)
	body := `{"resource":"d1.rows_read","window":"daily","observed_at":` + strconv.FormatInt(now.Unix(), 10) + `}`
	recorder := httptest.NewRecorder()
	handlers(journal, secret, nil).ServeHTTP(recorder, signedContinuityRequest(t, secret, body, now))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured status=%d", recorder.Code)
	}
	quotaStore := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	lifecycle := &quota.LifecycleController{Store: quotaStore, Policy: quota.QuotaPolicy{WarningFraction: .70, CriticalFraction: .90, MaxSampleAge: 20 * time.Minute}}
	bad := signedContinuityRequest(t, secret, body, now)
	bad.Header.Set("X-Testagram-Signature", strings.Repeat("0", 64))
	recorder = httptest.NewRecorder()
	handlers(journal, secret, lifecycle).ServeHTTP(recorder, bad)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status=%d", recorder.Code)
	}
}
