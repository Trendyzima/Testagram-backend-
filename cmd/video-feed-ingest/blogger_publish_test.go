package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const publishTestBlogID = "123456789012345"
const publishTestKey = "operation_key_1234567890"
const publishTestToken = "short-lived-test-access-token"

func newPublishTestServer(t *testing.T, stateDir string, provider *http.Client) *Server {
	t.Helper()
	s, err := NewServer(Config{
		ListenAddr:                       "127.0.0.1:0",
		SpoolDir:                         filepath.Join(t.TempDir(), "video-spool"),
		SpoolMaxBytes:                    1 << 20,
		SpoolMaxFiles:                    10,
		AccessClientID:                   "video-client-id",
		AccessClientSecret:               "video-client-secret-long-enough",
		HMACSecret:                       []byte("video-ingest-hmac-test-key-0123456789abcdef"),
		BloggerPublishRelayEnabled:       true,
		BloggerPublishStateDir:           stateDir,
		BloggerPublishAccessClientID:     "publish-client-id",
		BloggerPublishAccessClientSecret: "publish-client-secret-long-enough",
		BloggerPublishHMACSecret:         []byte("blogger-publish-hmac-test-key-0123456789"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if provider != nil {
		s.bloggerPublishClient = provider
	}
	return s
}

func publishTestInput() bloggerPublishRequest {
	metadata, _ := json.Marshal(map[string]string{"blueskiPublishKey": publishTestKey})
	return bloggerPublishRequest{
		AccessToken: publishTestToken, BlogID: publishTestBlogID, IdempotencyKey: publishTestKey,
		Title: "Dynamic relay test", Content: "<p>Integration test content</p>",
		Labels: []string{"integration-test", "tgpub_12345678901234567890123456789012"}, Draft: false, CustomMetadata: string(metadata),
	}
}

var publishNonceCounter atomic.Uint64

func publishSignedRequest(s *Server, input bloggerPublishRequest) *http.Request {
	body, _ := json.Marshal(input)
	r := httptest.NewRequest(http.MethodPost, "/v1/publish", strings.NewReader(string(body)))
	now := time.Now()
	timestamp := strconv.FormatInt(now.Unix(), 10)
	nonce := "publish-nonce-" + strconv.FormatUint(publishNonceCounter.Add(1), 10) + "-unique"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("CF-Access-Client-Id", s.cfg.BloggerPublishAccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.BloggerPublishAccessClientSecret)
	r.Header.Set("X-Testagram-Timestamp", timestamp)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.BloggerPublishHMACSecret, r.Method, r.URL.Path, timestamp, nonce, body))
	return r
}

func servePublish(s *Server, input bloggerPublishRequest) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, publishSignedRequest(s, input))
	return w
}

func providerPost(input bloggerPublishRequest) map[string]any {
	return map[string]any{
		"id": "987654321098765", "url": "https://example.blogspot.com/2027/01/dynamic-relay-test.html",
		"title": input.Title, "content": input.Content, "published": time.Now().UTC().Format(time.RFC3339),
		"labels": input.Labels, "customMetaData": input.CustomMetadata, "blog": map[string]string{"id": input.BlogID},
	}
}

func TestBloggerPublishReadinessRequiresSignedProbeAndDoesNotMutatePublishingState(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "publish-state")
	s := newPublishTestServer(t, stateDir, nil)
	body := []byte("{}")
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := "publish-ready-nonce-123456789"
	r := httptest.NewRequest(http.MethodPost, "/v1/publish/readyz", bytes.NewReader(body))
	r.Header.Set("CF-Access-Client-Id", s.cfg.BloggerPublishAccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.BloggerPublishAccessClientSecret)
	r.Header.Set("X-Testagram-Timestamp", timestamp)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.BloggerPublishHMACSecret, r.Method, r.URL.Path, timestamp, nonce, body))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("signed readiness probe returned %d: %s", w.Code, w.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["ready"] != true || result["mutated"] != false || result["role"] != "blogger-publish-relay" {
		t.Fatalf("unexpected readiness response: %#v", result)
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "auth-nonces" {
		t.Fatalf("readiness probe unexpectedly changed publish receipt state: %#v", entries)
	}
}

func TestBloggerPublishReadinessRejectsUnsignedProbe(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "publish-state")
	s := newPublishTestServer(t, stateDir, nil)
	r := httptest.NewRequest(http.MethodPost, "/v1/publish/readyz", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned readiness probe returned %d, want 401", w.Code)
	}
}

func TestBloggerPublishStartupRemovesLegacyPersistedPayloadFields(t *testing.T) {
	stateDir := t.TempDir()
	statePath := filepath.Join(stateDir, strings.Repeat("a", 64)+".json")
	legacy := map[string]any{
		"version":        1,
		"operation_hash": strings.Repeat("a", 64),
		"blog_hash":      strings.Repeat("b", 64),
		"payload_hash":   strings.Repeat("c", 64),
		"status":         "completed",
		"post_id":        "987654321098765",
		"post_url":       "https://owner.blogspot.com/2027/01/legacy.html",
		"title":          "legacy title that must not remain on the relay",
		"content":        "legacy body that must not remain on the relay",
		"access_token":   "legacy-provider-token-that-must-not-remain",
		"draft":          false,
		"updated_at":     time.Now().UTC(),
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	staleTempPath := filepath.Join(stateDir, ".legacy-publish-state.stale.tmp")
	if err := os.WriteFile(staleTempPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleTempPath, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	recentTempPath := filepath.Join(stateDir, ".legacy-publish-state.recent.tmp")
	if err := os.WriteFile(recentTempPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	_ = newPublishTestServer(t, stateDir, nil)
	if _, err := os.Stat(staleTempPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale temporary payload file was not removed: %v", err)
	}
	if _, err := os.Stat(recentTempPath); err != nil {
		t.Fatalf("recent temporary state was touched during possible multi-instance write: %v", err)
	}
	cleaned, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"legacy title", "legacy body", "legacy-provider-token", "\"title\"", "\"content\"", "\"access_token\""} {
		if bytes.Contains(cleaned, []byte(forbidden)) {
			t.Fatalf("legacy payload field %q remains in durable relay state: %s", forbidden, cleaned)
		}
	}
	var state bloggerPublishState
	if err := json.Unmarshal(cleaned, &state); err != nil {
		t.Fatal(err)
	}
	if state.Status != "completed" || state.PostID != "987654321098765" ||
		state.PostURL != "https://owner.blogspot.com/2027/01/legacy.html" {
		t.Fatalf("sanitization changed the durable receipt: %+v", state)
	}
}

func TestBloggerPublishDuplicateScanUsesDocumentedLabelsWithoutCustomMetadata(t *testing.T) {
	const marker = "tgpub_12345678901234567890123456789012"
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected provider method %s", r.Method)
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
			return
		}
		if got := r.URL.Query().Get("labels"); got != marker {
			t.Errorf("labels query=%q, want %q", got, marker)
		}
		statuses := r.URL.Query()["status"]
		if len(statuses) != 3 || statuses[0] != "LIVE" || statuses[1] != "DRAFT" || statuses[2] != "SCHEDULED" {
			t.Errorf("status query=%q, want three repeated supported enum values LIVE, DRAFT, SCHEDULED", statuses)
		}
		switch requests.Add(1) {
		case 1:
			if got := r.URL.Query().Get("pageToken"); got != "" {
				t.Errorf("first page token=%q, want empty", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken": "next page token",
				"items":         []any{},
			})
		case 2:
			if got := r.URL.Query().Get("pageToken"); got != "next page token" {
				t.Errorf("second page token=%q, want decoded continuation token", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{map[string]any{
					"id":        "987654321098766",
					"url":       "https://example.blogspot.com/2027/01/label-recovery.html",
					"title":     "Label recovery",
					"published": time.Now().UTC().Format(time.RFC3339),
					"labels":    []string{marker},
					"blog":      map[string]string{"id": publishTestBlogID},
				}},
			})
		default:
			t.Errorf("duplicate scan made unexpected request %d", requests.Load())
			http.Error(w, "too many requests", http.StatusTooManyRequests)
		}
	}))
	defer provider.Close()
	s := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), provider.Client())
	s.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)

	post, found, err := s.findBloggerOperation(
		context.Background(), publishTestToken, publishTestBlogID, publishTestKey, marker,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !found || post.ID != "987654321098766" || post.CustomMetaData != "" {
		t.Fatalf("expected label-only duplicate recovery, found=%v post=%+v", found, post)
	}
	if requests.Load() != 2 {
		t.Fatalf("duplicate scan requests=%d, want two pages", requests.Load())
	}
}

func TestBloggerPublishHandlerInsertsOnceAndReturnsDurableDuplicate(t *testing.T) {
	var inserts atomic.Int32
	input := publishTestInput()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+publishTestToken {
			t.Error("provider token missing or changed")
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case http.MethodPost:
			inserts.Add(1)
			_ = json.NewEncoder(w).Encode(providerPost(input))
		default:
			t.Errorf("unexpected provider method %s", r.Method)
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
		}
	}))
	defer provider.Close()
	stateDir := filepath.Join(t.TempDir(), "publisher-state")
	s := newPublishTestServer(t, stateDir, provider.Client())
	// Point the test client at the fake provider while preserving the production fixed-origin request path.
	s.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)

	first := servePublish(s, input)
	if first.Code != http.StatusOK {
		t.Fatalf("first publish status=%d body=%s", first.Code, first.Body.String())
	}
	second := servePublish(s, input)
	if second.Code != http.StatusOK {
		t.Fatalf("duplicate status=%d body=%s", second.Code, second.Body.String())
	}
	var duplicate bloggerPublishReceipt
	if err := json.Unmarshal(second.Body.Bytes(), &duplicate); err != nil {
		t.Fatal(err)
	}
	if !duplicate.Duplicate || duplicate.ID != "987654321098765" {
		t.Fatalf("unexpected duplicate receipt: %+v", duplicate)
	}
	if inserts.Load() != 1 {
		t.Fatalf("provider inserts=%d, want exactly one", inserts.Load())
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	stateFiles := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		stateFiles++
		raw, err := os.ReadFile(filepath.Join(stateDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{`"title"`, `"content"`, `"access_token"`} {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Fatalf("durable Blogger state contains forbidden payload field %s: %s", forbidden, raw)
			}
		}
	}
	if stateFiles != 1 {
		t.Fatalf("durable state files=%d, want exactly one", stateFiles)
	}
}

// rewriteBloggerOriginClient redirects only the fixed Blogger API origin to a local
// deterministic test server; all other destinations are rejected.
func rewriteBloggerOriginClient(base *http.Client, target string) *http.Client {
	copyClient := *base
	copyClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	copyClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "www.googleapis.com" || !strings.HasPrefix(req.URL.Path, "/blogger/v3/") {
			return nil, os.ErrPermission
		}
		clone := req.Clone(req.Context())
		clone.URL.Scheme = strings.SplitN(target, "://", 2)[0]
		clone.URL.Host = strings.TrimPrefix(target, clone.URL.Scheme+"://")
		return transport.RoundTrip(clone)
	})
	return &copyClient
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBloggerPublishProviderQuotaIsNotRelayCapacity(t *testing.T) {
	input := publishTestInput()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			return
		}
		w.Header().Set("Retry-After", "60")
		http.Error(w, "quota", http.StatusTooManyRequests)
	}))
	defer provider.Close()
	s := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	s.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	response := servePublish(s, input)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var result bloggerPublishReceipt
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.FailureStage != "provider" {
		t.Fatalf("quota misclassified as %q", result.FailureStage)
	}

	s.publishSem <- struct{}{}
	s.publishSem <- struct{}{}
	s.publishSem <- struct{}{}
	s.publishSem <- struct{}{}
	relay := servePublish(s, input)
	if relay.Code != http.StatusTooManyRequests {
		t.Fatalf("relay status=%d", relay.Code)
	}
	if err := json.Unmarshal(relay.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.FailureStage != "relay" {
		t.Fatalf("capacity misclassified as %q", result.FailureStage)
	}
}

func TestBloggerPublishRecoversAcceptedInsertAfterRestartAndLostResponse(t *testing.T) {
	input := publishTestInput()
	var mu sync.Mutex
	var saved map[string]any
	var inserts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			current := saved
			mu.Unlock()
			items := []any{}
			if current != nil {
				items = append(items, current)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case http.MethodPost:
			inserts.Add(1)
			mu.Lock()
			saved = providerPost(input)
			mu.Unlock()
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Error("test server does not support hijacking")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		default:
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
		}
	}))
	defer provider.Close()
	stateDir := filepath.Join(t.TempDir(), "publisher-state")
	first := newPublishTestServer(t, stateDir, nil)
	first.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	uncertain := servePublish(first, input)
	if uncertain.Code != http.StatusBadGateway {
		t.Fatalf("first status=%d body=%s", uncertain.Code, uncertain.Body.String())
	}
	var unknown bloggerPublishReceipt
	if err := json.Unmarshal(uncertain.Body.Bytes(), &unknown); err != nil {
		t.Fatal(err)
	}
	if unknown.PublishStatus != "unknown" {
		t.Fatalf("expected unknown outcome: %+v", unknown)
	}

	restarted := newPublishTestServer(t, stateDir, nil)
	restarted.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	recovered := servePublish(restarted, input)
	if recovered.Code != http.StatusOK {
		t.Fatalf("recovery status=%d body=%s", recovered.Code, recovered.Body.String())
	}
	if inserts.Load() != 1 {
		t.Fatalf("provider inserts=%d after recovery", inserts.Load())
	}
}

func TestBloggerPublishTwoInstancesShareAtomicOperationClaim(t *testing.T) {
	input := publishTestInput()
	var inserts atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			return
		}
		inserts.Add(1)
		close(entered)
		<-release
		_ = json.NewEncoder(w).Encode(providerPost(input))
	}))
	defer provider.Close()
	stateDir := filepath.Join(t.TempDir(), "shared-publisher-state")
	first := newPublishTestServer(t, stateDir, nil)
	second := newPublishTestServer(t, stateDir, nil)
	first.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	second.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)

	var firstResponse *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() { firstResponse = servePublish(first, input); close(done) }()
	<-entered
	secondResponse := servePublish(second, input)
	if secondResponse.Code != http.StatusConflict {
		t.Fatalf("second instance status=%d body=%s", secondResponse.Code, secondResponse.Body.String())
	}
	close(release)
	<-done
	if firstResponse.Code != http.StatusOK {
		t.Fatalf("first instance status=%d body=%s", firstResponse.Code, firstResponse.Body.String())
	}
	if inserts.Load() != 1 {
		t.Fatalf("concurrent provider inserts=%d, want 1", inserts.Load())
	}
}

func TestBloggerPublishRejectsInvalidMetadataAndAccessSignature(t *testing.T) {
	s := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	input := publishTestInput()
	input.CustomMetadata = "{}"
	response := servePublish(s, input)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid metadata status=%d", response.Code)
	}
	request := publishSignedRequest(s, publishTestInput())
	request.Header.Set("X-Testagram-Signature", strings.Repeat("0", 64))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, request)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("invalid signature status=%d", w.Code)
	}
}

func TestBloggerPublishRejectsOperationKeyReusedForDifferentPayload(t *testing.T) {
	input := publishTestInput()
	var inserts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			return
		}
		inserts.Add(1)
		_ = json.NewEncoder(w).Encode(providerPost(input))
	}))
	defer provider.Close()
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	srv.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	first := servePublish(srv, input)
	if first.Code != http.StatusOK {
		t.Fatalf("first publish status=%d body=%s", first.Code, first.Body.String())
	}
	changed := input
	changed.Title = "Different payload under the same key"
	second := servePublish(srv, changed)
	if second.Code != http.StatusConflict {
		t.Fatalf("changed payload status=%d body=%s", second.Code, second.Body.String())
	}
	if inserts.Load() != 1 {
		t.Fatalf("provider inserts=%d, want one", inserts.Load())
	}
}

func TestBloggerPublishFailsClosedWhenDuplicateScanIsIncomplete(t *testing.T) {
	input := publishTestInput()
	var inserts atomic.Int32
	var pages atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			pages.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "nextPageToken": "next-page"})
			return
		}
		inserts.Add(1)
		http.Error(w, "insert must not happen", http.StatusInternalServerError)
	}))
	defer provider.Close()
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	srv.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	response := servePublish(srv, input)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if pages.Load() != maxBloggerPublishPages {
		t.Fatalf("pages=%d, want %d", pages.Load(), maxBloggerPublishPages)
	}
	if inserts.Load() != 0 {
		t.Fatalf("provider inserts=%d after incomplete scan", inserts.Load())
	}
}

func TestBloggerPublishFailsClosedWhenMultiplePostsShareOperationKey(t *testing.T) {
	input := publishTestInput()
	var inserts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			items := []any{
				map[string]any{"id": "987654321098765", "customMetaData": input.CustomMetadata, "blog": map[string]string{"id": input.BlogID}},
				map[string]any{"id": "987654321098766", "customMetaData": input.CustomMetadata, "blog": map[string]string{"id": input.BlogID}},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
			return
		}
		inserts.Add(1)
		http.Error(w, "insert must not happen", http.StatusInternalServerError)
	}))
	defer provider.Close()
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	srv.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	response := servePublish(srv, input)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if inserts.Load() != 0 {
		t.Fatalf("provider inserts=%d after duplicate collision", inserts.Load())
	}
}

func TestBloggerPublishProviderQuotaDuringPreflightIsNotRelayCapacity(t *testing.T) {
	input := publishTestInput()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "45")
		http.Error(w, "quota", http.StatusTooManyRequests)
	}))
	defer provider.Close()
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	srv.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	response := servePublish(srv, input)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var receipt bloggerPublishReceipt
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.FailureStage != "provider" || receipt.RetryAfter != "45" {
		t.Fatalf("provider quota misclassified: %+v", receipt)
	}
}

func TestBloggerPublishFinalizesVerifiedSourceDraftInPlace(t *testing.T) {
	input := publishTestInput()
	input.SourcePostID = "987654321098765"
	var gets, patches, publishes, inserts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/posts/"+input.SourcePostID):
			gets.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": input.SourcePostID, "blog": map[string]string{"id": input.BlogID},
				"title": "Existing media draft", "content": "<p>media</p>", "status": "DRAFT",
			})
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/posts/"+input.SourcePostID):
			patches.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": input.SourcePostID, "blog": map[string]string{"id": input.BlogID},
				"title": input.Title, "content": input.Content, "customMetaData": input.CustomMetadata,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/posts/"+input.SourcePostID+"/publish"):
			publishes.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": input.SourcePostID, "blog": map[string]string{"id": input.BlogID},
				"title": input.Title, "url": "https://owner.blogspot.com/2027/01/finalized.html",
				"published": time.Now().UTC().Format(time.RFC3339), "customMetaData": input.CustomMetadata,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/posts/"):
			inserts.Add(1)
			http.Error(w, "must not create a replacement post", http.StatusInternalServerError)
		default:
			http.Error(w, "unexpected provider route", http.StatusMethodNotAllowed)
		}
	}))
	defer provider.Close()
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	srv.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	response := servePublish(srv, input)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var receipt bloggerPublishReceipt
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.ID != input.SourcePostID || !receipt.Published || receipt.Draft {
		t.Fatalf("unexpected final receipt: %+v", receipt)
	}
	if gets.Load() != 1 || patches.Load() != 1 || publishes.Load() != 1 || inserts.Load() != 0 {
		t.Fatalf("get=%d patch=%d publish=%d insert=%d", gets.Load(), patches.Load(), publishes.Load(), inserts.Load())
	}
}

func TestBloggerPublishRejectsQueryAndWhitespaceBearingAccessToken(t *testing.T) {
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	input := publishTestInput()
	request := publishSignedRequest(srv, input)
	request.URL.RawQuery = "unexpected=1"
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, request)
	if w.Code != http.StatusNotFound {
		t.Fatalf("query-bearing target status=%d", w.Code)
	}

	input.AccessToken = "token with whitespace"
	response := servePublish(srv, input)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("space-bearing token status=%d body=%s", response.Code, response.Body.String())
	}
	input.AccessToken = "token\twith-tab"
	response = servePublish(srv, input)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("tab-bearing token status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestBloggerPublishReconcilesFoundDraftBeforeSuccessReceipt(t *testing.T) {
	input := publishTestInput()
	var lists, publishes, inserts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/posts"):
			lists.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				map[string]any{"id": "987654321098765", "blog": map[string]string{"id": input.BlogID},
					"title": input.Title, "url": "https://owner.blogspot.com/2027/01/existing.html",
					"customMetaData": input.CustomMetadata, "status": "DRAFT"},
			}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/posts/987654321098765/publish"):
			publishes.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "987654321098765", "blog": map[string]string{"id": input.BlogID},
				"title": input.Title, "url": "https://owner.blogspot.com/2027/01/existing.html",
				"published": time.Now().UTC().Format(time.RFC3339), "customMetaData": input.CustomMetadata,
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/posts/"):
			inserts.Add(1)
			http.Error(w, "duplicate insert forbidden", http.StatusInternalServerError)
		default:
			http.Error(w, "unexpected provider route", http.StatusMethodNotAllowed)
		}
	}))
	defer provider.Close()
	srv := newPublishTestServer(t, filepath.Join(t.TempDir(), "publisher-state"), nil)
	srv.bloggerPublishClient = rewriteBloggerOriginClient(provider.Client(), provider.URL)
	response := servePublish(srv, input)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var receipt bloggerPublishReceipt
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if !receipt.Published || receipt.Draft || receipt.ID != "987654321098765" {
		t.Fatalf("false provider state in receipt: %+v", receipt)
	}
	if lists.Load() != 1 || publishes.Load() != 1 || inserts.Load() != 0 {
		t.Fatalf("lists=%d publishes=%d inserts=%d", lists.Load(), publishes.Load(), inserts.Load())
	}
}
