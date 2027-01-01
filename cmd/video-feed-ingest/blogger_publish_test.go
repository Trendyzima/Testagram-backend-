package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type bloggerPublishRoundTripper func(*http.Request) (*http.Response, error)

func (f bloggerPublishRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func signedPublishRequest(t *testing.T, s *Server, input bloggerPublishRequest, nonce string) *http.Request {
	t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, bloggerPublishPath, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	timestamp := time.Now().Unix()
	ts := fmtInt(timestamp)
	r.Header.Set("X-Testagram-Timestamp", ts)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.BloggerPublishHMACSecret, r.Method, r.URL.Path, ts, nonce, body))
	r.Header.Set("CF-Access-Client-Id", s.cfg.BloggerPublishAccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.BloggerPublishAccessClientSecret)
	return r
}

func validBloggerPublishRequest() bloggerPublishRequest {
	return bloggerPublishRequest{
		AccessToken:    "test-google-access-token-0123456789",
		BlogID:         "123456789012345",
		IdempotencyKey: "blueski_operation_123456789",
		Title:          "A test post",
		Content:        "<p>Published through the hybrid route.</p>",
		Labels:         []string{"test"},
		CustomMetadata: `{"testagram":{"schema":"testagram.blogger-metadata.v1"}}`,
	}
}

func TestHybridBloggerPublishPreflightsAndInsertsWithSharedOperationKey(t *testing.T) {
	s := testServer(t)
	calls := 0
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer test-google-access-token-0123456789" {
			t.Fatalf("Blogger access token was not forwarded to the provider request")
		}
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"items":[]}`))}, nil
		}
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected Blogger method: %s", r.Method)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var post map[string]any
		if json.Unmarshal(raw, &post) != nil {
			t.Fatal("invalid Blogger insert payload")
		}
		var metadata map[string]any
		if json.Unmarshal([]byte(post["customMetaData"].(string)), &metadata) != nil {
			t.Fatal("custom metadata was not valid JSON")
		}
		if metadata["blueskiPublishKey"] != "blueski_operation_123456789" {
			t.Fatalf("shared operation key missing from Blogger metadata: %#v", metadata)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"123456789012345","url":"https://owner.blogspot.com/2027/01/test.html","title":"A test post","blog":{"id":"123456789012345"}}`))}, nil
	})
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-nonce-123456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusOK || calls != 2 {
		t.Fatalf("expected preflight + insert success, got status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
	var result bloggerPublishResult
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.PublishStatus != "succeeded" || result.ID == "" || result.Duplicate {
		t.Fatalf("unexpected hybrid publish result: %+v", result)
	}
}

func TestHybridBloggerPublishReconcilesExistingOperationWithoutInsert(t *testing.T) {
	s := testServer(t)
	calls := 0
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet {
			t.Fatal("duplicate operation must never issue a second Blogger insert")
		}
		metadata, _ := json.Marshal(map[string]string{"blueskiPublishKey": "blueski_operation_123456789"})
		payload, _ := json.Marshal(map[string]any{"items": []any{map[string]any{
			"id": "123456789012345", "url": "https://owner.blogspot.com/2027/01/test.html",
			"title": "A test post", "customMetaData": string(metadata),
			"blog": map[string]string{"id": "123456789012345"},
		}}})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-nonce-223456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	var result bloggerPublishResult
	if w.Code != http.StatusOK || calls != 1 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Duplicate {
		t.Fatalf("expected duplicate reconciliation without insert, status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
}

func TestHybridBloggerPublishFailsClosedWhenProviderPreflightIsRateLimited(t *testing.T) {
	s := testServer(t)
	calls := 0
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"quota exceeded"}}`))}, nil
	})
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-nonce-323456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusTooManyRequests || calls != 1 || !strings.Contains(w.Body.String(), `"publishStatus":"failed"`) {
		t.Fatalf("expected provider rate-limit without insert, status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
}

func TestHybridBloggerPublishFinalizesVerifiedMemberOwnedMediaDraft(t *testing.T) {
	s := testServer(t)
	methods := []string{}
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawQuery, "maxResults=100"):
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"items":[]}`))}, nil
		case r.Method == http.MethodGet:
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"123456789012346","status":"DRAFT","blog":{"id":"123456789012345"}}`))}, nil
		case r.Method == http.MethodPatch:
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if json.Unmarshal(raw, &payload) != nil {
				t.Fatal("invalid Blogger draft patch payload")
			}
			var metadata map[string]any
			if json.Unmarshal([]byte(payload["customMetaData"].(string)), &metadata) != nil ||
				metadata["blueskiPublishKey"] != "blueski_operation_123456789" {
				t.Fatal("shared operation key missing from media-draft metadata")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"123456789012346","status":"DRAFT","blog":{"id":"123456789012345"}}`))}, nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/publish"):
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"123456789012346","status":"LIVE","url":"https://owner.blogspot.com/2027/01/media.html","title":"Media post","published":"2027-01-01T10:00:00Z","blog":{"id":"123456789012345"}}`))}, nil
		default:
			t.Fatalf("unexpected Blogger request: %s %s", r.Method, r.URL.String())
			return nil, nil
		}
	})
	input := validBloggerPublishRequest()
	input.SourcePostID = "123456789012346"
	r := signedPublishRequest(t, s, input, "publish-nonce-423456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	var result bloggerPublishResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
		result.PublishStatus != "succeeded" || !result.Published || result.ID != input.SourcePostID {
		t.Fatalf("expected verified media draft to publish through hybrid route, status=%d body=%s", w.Code, w.Body.String())
	}
	if len(methods) != 4 || !strings.HasPrefix(methods[0], "GET ") ||
		!strings.HasPrefix(methods[1], "GET ") || !strings.HasPrefix(methods[2], "PATCH ") ||
		!strings.HasPrefix(methods[3], "POST ") {
		t.Fatalf("unexpected media-draft request sequence: %#v", methods)
	}
}

func TestBloggerPublishRejectsVideoIngestServiceCredentials(t *testing.T) {
	s := testServer(t)
	input := validBloggerPublishRequest()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, bloggerPublishPath, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	ts := fmtInt(time.Now().Unix())
	nonce := "video-ingest-nonce-523456789"
	r.Header.Set("X-Testagram-Timestamp", ts)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.HMACSecret, r.Method, r.URL.Path, ts, nonce, body))
	r.Header.Set("CF-Access-Client-Id", s.cfg.AccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.AccessClientSecret)
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("video-ingest credentials must not authorize Blogger publishing, got %d", w.Code)
	}
}

func TestVideoIngestRejectsBloggerPublishServiceCredentials(t *testing.T) {
	s := testServer(t)
	body := []byte(`{"job_id":"job_1234567890123456","blog_id":"123456789012345"}`)
	r := httptest.NewRequest(http.MethodPost, "/v1/jobs", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	ts := fmtInt(time.Now().Unix())
	nonce := "publish-route-nonce-623456789"
	r.Header.Set("X-Testagram-Timestamp", ts)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.BloggerPublishHMACSecret, r.Method, r.URL.Path, ts, nonce, body))
	r.Header.Set("CF-Access-Client-Id", s.cfg.BloggerPublishAccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.BloggerPublishAccessClientSecret)
	w := httptest.NewRecorder()
	s.handleJob(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("Blogger-publish credentials must not authorize video ingestion, got %d", w.Code)
	}
}

func TestBloggerPublishFailsClosedWhenDedicatedCredentialsAreMissing(t *testing.T) {
	s := testServer(t)
	s.cfg.BloggerPublishAccessClientID = ""
	s.cfg.BloggerPublishAccessClientSecret = ""
	s.cfg.BloggerPublishHMACSecret = nil
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-nonce-723456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"failureStage":"relay"`) {
		t.Fatalf("expected relay unavailable without dedicated credentials, got status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestBloggerPublishReturnsRelay429WhenConcurrencyIsSaturated(t *testing.T) {
	s := testServer(t)
	for i := 0; i < cap(s.publishSem); i++ {
		s.publishSem <- struct{}{}
	}
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-nonce-823456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), `"failureStage":"relay"`) {
		t.Fatalf("expected safe relay-capacity 429, got status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestNewServerRejectsPublishCredentialsReusedFromVideoIngest(t *testing.T) {
	s := testServer(t)
	cfg := s.cfg
	cfg.SpoolDir = t.TempDir()
	cfg.BloggerPublishAccessClientID = cfg.AccessClientID
	if _, err := NewServer(cfg); err == nil {
		t.Fatal("expected publish Access credentials reused from video-ingest to be rejected")
	}
	cfg = s.cfg
	cfg.SpoolDir = t.TempDir()
	cfg.BloggerPublishHMACSecret = cfg.HMACSecret
	if _, err := NewServer(cfg); err == nil {
		t.Fatal("expected publish HMAC key reused from video-ingest to be rejected")
	}
}

func TestHybridBloggerPublishFailsClosedWhenMultiplePostsShareOperationKey(t *testing.T) {
	s := testServer(t)
	calls := 0
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet {
			t.Fatal("multiple operation-key matches must never trigger a Blogger insert")
		}
		metadata, _ := json.Marshal(map[string]string{"blueskiPublishKey": "blueski_operation_123456789"})
		payload, _ := json.Marshal(map[string]any{"items": []any{
			map[string]any{"id": "123456789012346", "url": "https://owner.blogspot.com/2027/01/one.html", "customMetaData": string(metadata), "blog": map[string]string{"id": "123456789012345"}},
			map[string]any{"id": "123456789012347", "url": "https://owner.blogspot.com/2027/01/two.html", "customMetaData": string(metadata), "blog": map[string]string{"id": "123456789012345"}},
		}})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-nonce-823456789")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusBadGateway || calls != 1 || !strings.Contains(w.Body.String(), `"publishStatus":"unknown"`) {
		t.Fatalf("expected ambiguous duplicate state to fail closed without insert, status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
}

func TestHybridBloggerPublishRecoversLostInsertResponseAfterRelayRestart(t *testing.T) {
	input := validBloggerPublishRequest()
	metadata, _ := json.Marshal(map[string]string{"blueskiPublishKey": input.IdempotencyKey})
	created := false
	insertCalls := 0
	transport := bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			items := []any{}
			if created {
				items = append(items, map[string]any{
					"id":             "123456789012349",
					"url":            "https://owner.blogspot.com/2027/01/recovered.html",
					"title":          input.Title,
					"customMetaData": string(metadata),
					"blog":           map[string]string{"id": input.BlogID},
				})
			}
			payload, _ := json.Marshal(map[string]any{"items": items})
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload))}, nil
		}
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected provider method %s", r.Method)
		}
		insertCalls++
		created = true
		return nil, errors.New("simulated connection loss after provider acceptance")
	})

	first := testServer(t)
	first.client.Transport = transport
	firstRequest := signedPublishRequest(t, first, input, "publish-restart-nonce-123456")
	firstResponse := httptest.NewRecorder()
	first.handleBloggerPublish(firstResponse, firstRequest)
	if firstResponse.Code != http.StatusBadGateway ||
		!strings.Contains(firstResponse.Body.String(), "\"publishStatus\":\"unknown\"") ||
		insertCalls != 1 {
		t.Fatalf("expected ambiguous first response after one provider insert, status=%d inserts=%d body=%s",
			firstResponse.Code, insertCalls, firstResponse.Body.String())
	}

	restarted := testServer(t)
	restarted.client.Transport = transport
	retryRequest := signedPublishRequest(t, restarted, input, "publish-restart-nonce-223456")
	retryResponse := httptest.NewRecorder()
	restarted.handleBloggerPublish(retryResponse, retryRequest)

	var result bloggerPublishResult
	if retryResponse.Code != http.StatusOK ||
		json.Unmarshal(retryResponse.Body.Bytes(), &result) != nil ||
		result.PublishStatus != "succeeded" || !result.Duplicate ||
		result.ID != "123456789012349" || insertCalls != 1 {
		t.Fatalf("expected restart recovery by Blogger metadata without second insert, status=%d inserts=%d body=%s",
			retryResponse.Code, insertCalls, retryResponse.Body.String())
	}
}

func TestHybridBloggerPublishDistinguishesProviderQuotaFromRelayCapacity(t *testing.T) {
	s := testServer(t)
	providerCalls := 0
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		providerCalls++
		if r.Method != http.MethodGet {
			t.Fatalf("provider quota response must stop before insert, got %s", r.Method)
		}
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Blogger quota exceeded"}}`)),
		}, nil
	})
	r := signedPublishRequest(t, s, validBloggerPublishRequest(), "publish-quota-nonce-123456")
	w := httptest.NewRecorder()
	s.handleBloggerPublish(w, r)
	if w.Code != http.StatusTooManyRequests || providerCalls != 1 ||
		!strings.Contains(w.Body.String(), "\"failureStage\":\"provider\"") ||
		strings.Contains(w.Body.String(), "\"failureStage\":\"relay\"") {
		t.Fatalf("expected provider quota classification, status=%d calls=%d body=%s", w.Code, providerCalls, w.Body.String())
	}
}

func TestHybridBloggerPublishSerializesConcurrentSameOperationKey(t *testing.T) {
	s := testServer(t)
	input := validBloggerPublishRequest()
	metadata, _ := json.Marshal(map[string]string{"blueskiPublishKey": input.IdempotencyKey})
	var mu sync.Mutex
	created := false
	insertCalls := 0
	s.client.Transport = bloggerPublishRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			mu.Lock()
			exists := created
			mu.Unlock()
			items := []any{}
			if exists {
				items = append(items, map[string]any{
					"id":             "123456789012348",
					"url":            "https://owner.blogspot.com/2027/01/concurrent.html",
					"title":          input.Title,
					"customMetaData": string(metadata),
					"blog":           map[string]string{"id": input.BlogID},
				})
			}
			payload, _ := json.Marshal(map[string]any{"items": items})
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload))}, nil
		}
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected provider method %s", r.Method)
		}
		mu.Lock()
		insertCalls++
		created = true
		mu.Unlock()
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(
			`{"id":"123456789012348","url":"https://owner.blogspot.com/2027/01/concurrent.html","title":"A test post","blog":{"id":"123456789012345"}}`))}, nil
	})

	type outcome struct {
		status int
		body   string
	}
	outcomes := make(chan outcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, nonce := range []string{"publish-concurrent-nonce-12345", "publish-concurrent-nonce-67890"} {
		wg.Add(1)
		go func(nonce string) {
			defer wg.Done()
			<-start
			req := signedPublishRequest(t, s, input, nonce)
			recorder := httptest.NewRecorder()
			s.handleBloggerPublish(recorder, req)
			outcomes <- outcome{status: recorder.Code, body: recorder.Body.String()}
		}(nonce)
	}
	close(start)
	wg.Wait()
	close(outcomes)
	successes := 0
	duplicates := 0
	for result := range outcomes {
		var decoded bloggerPublishResult
		if result.status != http.StatusOK || json.Unmarshal([]byte(result.body), &decoded) != nil || decoded.PublishStatus != "succeeded" {
			t.Fatalf("concurrent same-key operation did not reconcile successfully: status=%d body=%s", result.status, result.body)
		}
		successes++
		if decoded.Duplicate {
			duplicates++
		}
	}
	if successes != 2 || duplicates != 1 || insertCalls != 1 {
		t.Fatalf("expected one insert and one duplicate receipt, successes=%d duplicates=%d inserts=%d", successes, duplicates, insertCalls)
	}
}
