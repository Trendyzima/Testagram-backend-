package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	relay "github.com/Trendyzima/Testagram-backend-/internal/federationrelay"
)

func TestOptionalFederationRelayIsDisabledByDefault(t *testing.T) {
	server, err := NewServer(Config{
		SpoolDir:           t.TempDir(),
		SpoolMaxBytes:      1 << 20,
		SpoolMaxFiles:      4,
		AccessClientID:     "video-access-id",
		AccessClientSecret: "video-access-secret-0123456789",
		HMACSecret:         []byte("video-ingest-hmac-secret-0123456789abcdef"),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8788/v1/relay/jobs", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled relay route status=%d", rec.Code)
	}
}

func TestOptionalFederationRelayUsesSeparateHMACAndAccessCredentials(t *testing.T) {
	now := time.Now().UTC()
	relayKey := []byte("federation-relay-secret-0123456789abcdef")
	cfg := Config{
		SpoolDir:                          t.TempDir(),
		SpoolMaxBytes:                     1 << 20,
		SpoolMaxFiles:                     4,
		AccessClientID:                    "video-access-id",
		AccessClientSecret:                "video-access-secret-0123456789",
		HMACSecret:                        []byte("video-ingest-hmac-secret-0123456789abcdef"),
		FederationRelayEnabled:            true,
		FederationRelaySpoolDir:           t.TempDir(),
		FederationRelayHMACSecret:         relayKey,
		FederationRelayAccessClientID:     "relay-access-id",
		FederationRelayAccessClientSecret: "relay-access-secret",
		FederationRelayMainURL:            "https://api.blueski.top",
	}
	server, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	job := relay.Job{
		Version:        1,
		ID:             "integration_job",
		DeliveryID:     "integration_delivery",
		ActivityID:     "https://api.blueski.top/ap/activities/integration_job",
		IdempotencyKey: "activity:integration_job",
		LeaseToken:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		CreatedAt:      now.Add(-time.Second),
		ExpiresAt:      now.Add(10 * time.Minute),
		Attempt:        0,
	}
	body, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	auth := &relay.Authenticator{
		HMACKey:            relayKey,
		AccessClientID:     cfg.FederationRelayAccessClientID,
		AccessClientSecret: cfg.FederationRelayAccessClientSecret,
	}
	req := httptest.NewRequest(http.MethodPost, "https://ingest.blueski.top/v1/relay/jobs", bytes.NewReader(body))
	req.Header = auth.Sign(http.MethodPost, req.URL.EscapedPath(), body, now, "integration_nonce_0123456789")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("relay offer status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestOptionalFederationRelayRejectsReusedVideoIngestAccessToken(t *testing.T) {
	key := []byte("federation-relay-hmac-secret-0123456789")
	accessID := "same-access-id"
	accessSecret := "same-access-secret-0123456789"
	_, err := NewServer(Config{
		SpoolDir:                          t.TempDir(),
		SpoolMaxBytes:                     1 << 20,
		SpoolMaxFiles:                     4,
		AccessClientID:                    accessID,
		AccessClientSecret:                accessSecret,
		HMACSecret:                        []byte("video-ingest-hmac-secret-0123456789abcdef"),
		FederationRelayEnabled:            true,
		FederationRelaySpoolDir:           t.TempDir(),
		FederationRelayHMACSecret:         key,
		FederationRelayAccessClientID:     accessID,
		FederationRelayAccessClientSecret: accessSecret,
		FederationRelayMainURL:            "https://api.blueski.top",
	})
	if err == nil {
		t.Fatal("relay reused the video-ingest Access service token")
	}
}
