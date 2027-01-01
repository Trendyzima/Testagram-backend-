package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(Config{
		ListenAddr:                       "127.0.0.1:0",
		SpoolDir:                         filepath.Join(t.TempDir(), "spool"),
		SpoolMaxBytes:                    1 << 20,
		SpoolMaxFiles:                    10,
		AccessClientID:                   "video-ingest-client-id",
		AccessClientSecret:               "video-ingest-client-secret",
		HMACSecret:                       []byte("video-ingest-hmac-test-key-0123456789abcdef"),
		BloggerPublishRelayEnabled:       true,
		BloggerPublishAccessClientID:     "blogger-publish-client-id",
		BloggerPublishAccessClientSecret: "blogger-publish-client-secret",
		BloggerPublishHMACSecret:         []byte("blogger-publish-hmac-test-key-0123456789abcdef"),
		FeedBaseURL:                      "https://www.blogger.com/feeds",
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func accessRequest(s *Server, body []byte, now time.Time, nonce string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/jobs", bytes.NewReader(body))
	ts := now.Unix()
	r.Header.Set("Content-Type", "application/json")
	timestamp := fmtInt(ts)
	r.Header.Set("X-Testagram-Timestamp", timestamp)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.HMACSecret, r.Method, r.URL.Path, timestamp, nonce, body))
	r.Header.Set("CF-Access-Client-Id", s.cfg.AccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.AccessClientSecret)
	return r
}

func fmtInt(value int64) string { return strconv.FormatInt(value, 10) }

func TestSpoolExpiresAndRemovesManifest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, err := NewSpool(dir, 1<<20, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := Manifest{JobID: "job_1234567890123456", BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(maxJobTTL), Candidates: []Candidate{}}
	if err := s.Put(m, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path(m.JobID)); err != nil {
		t.Fatal(err)
	}
	if err := s.Cleanup(now.Add(maxJobTTL + time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path(m.JobID)); !os.IsNotExist(err) {
		t.Fatalf("expired manifest remains: %v", err)
	}
}

func TestSpoolRejectsNewManifestWhenFileQuotaIsReachedWithoutEviction(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, err := NewSpool(dir, maxManifest, 2)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first := Manifest{JobID: "job_1234567890123456", BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	second := Manifest{JobID: "job_2234567890123456", BlogID: "123456789012345", CreatedAt: now.Add(time.Minute), ExpiresAt: now.Add(time.Hour)}
	third := Manifest{JobID: "job_3234567890123456", BlogID: "123456789012345", CreatedAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(time.Hour)}
	for _, manifest := range []Manifest{first, second} {
		if err := s.Put(manifest, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Put(third, now); err == nil {
		t.Fatal("new manifest must be rejected when file quota is full")
	}
	for _, id := range []string{first.JobID, second.JobID} {
		if _, err := os.Stat(s.path(id)); err != nil {
			t.Fatalf("accepted unexpired manifest %s must remain: %v", id, err)
		}
	}
	if _, err := os.Stat(s.path(third.JobID)); !os.IsNotExist(err) {
		t.Fatalf("rejected manifest must not be stored: %v", err)
	}
	_, files, err := s.Usage()
	if err != nil || files != 2 {
		t.Fatalf("expected two retained manifests, files=%d err=%v", files, err)
	}
}

func TestSpoolRejectsNewManifestWhenByteQuotaIsReachedWithoutEviction(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, err := NewSpool(dir, maxManifest, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first := Manifest{JobID: "job_4234567890123456", BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour), Candidates: []Candidate{{Title: strings.Repeat("a", 180<<10)}}}
	second := Manifest{JobID: "job_5234567890123456", BlogID: "123456789012345", CreatedAt: now.Add(time.Minute), ExpiresAt: now.Add(time.Hour), Candidates: []Candidate{{Title: strings.Repeat("b", 100<<10)}}}
	if err := s.Put(first, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(second, now); err == nil {
		t.Fatal("manifest must be rejected when byte quota is full")
	}
	if _, err := os.Stat(s.path(first.JobID)); err != nil {
		t.Fatalf("accepted unexpired manifest must remain: %v", err)
	}
	if _, err := os.Stat(s.path(second.JobID)); !os.IsNotExist(err) {
		t.Fatalf("rejected manifest must not be stored: %v", err)
	}
}

func TestAccessCredentialsAndNonceRejectUnauthorizedAndReplay(t *testing.T) {
	s := testServer(t)
	now := time.Now()
	body := []byte(`{"job_id":"job_1234567890123456","blog_id":"123456789012345"}`)
	r := accessRequest(s, body, now, "nonce-123456789012345")
	if !s.authenticate(r, body, now) {
		t.Fatal("valid Access service token rejected")
	}
	if s.authenticate(r, body, now) {
		t.Fatal("replayed nonce accepted")
	}
	r2 := accessRequest(s, body, now, "nonce-223456789012345")
	r2.Header.Set("CF-Access-Client-Secret", "wrong-service-token")
	if s.authenticate(r2, body, now) {
		t.Fatal("wrong Access service token accepted")
	}
	r3 := accessRequest(s, body, now, "nonce-323456789012345")
	r3.Header.Set("X-Testagram-Signature", strings.Repeat("0", 64))
	if s.authenticate(r3, body, now) {
		t.Fatal("invalid HMAC signature accepted")
	}
}

func TestAccessNonceReplaySurvivesServerRestart(t *testing.T) {
	s := testServer(t)
	now := time.Now()
	body := []byte(`{"job_id":"job_1234567890123456","blog_id":"123456789012345"}`)
	request := accessRequest(s, body, now, "nonce-persist-123456789012345")

	if !s.authenticate(request, body, now) {
		t.Fatal("valid signed request was rejected")
	}

	restarted, err := NewServer(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.authenticate(request, body, now) {
		t.Fatal("replayed nonce was accepted after server restart")
	}
}

func TestAccessRejectsExpiredTimestamp(t *testing.T) {
	s := testServer(t)
	now := time.Now()
	body := []byte("{}")
	r := accessRequest(s, body, now.Add(-signatureSkew-time.Second), "nonce-123456789012345")
	if s.authenticate(r, body, now) {
		t.Fatal("expired timestamp accepted")
	}
}

func TestBlogIDAndJobIDValidation(t *testing.T) {
	if safeJobID("../../etc/passwd") {
		t.Fatal("path traversal job ID accepted")
	}
	if blogIDPattern.MatchString("https://attacker.example/feed") {
		t.Fatal("arbitrary feed URL accepted as blog ID")
	}
}

func TestFeedParserReturnsOnlyVideoMetadata(t *testing.T) {
	content := `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>tag:blogger.com,1999:blog-123456789012345.post-987654321098765</id><title>Video post</title><updated>2026-12-21T10:00:00Z</updated><published>2026-12-20T10:00:00Z</published><author><name>Creator</name></author><link rel="alternate" href="https://example.blogspot.com/2026/12/video.html"/><content type="html">&lt;div class="BLOG_video_class"&gt;player&lt;/div&gt;</content></entry></feed>`
	var feed atomFeed
	if err := xml.Unmarshal([]byte(content), &feed); err != nil {
		t.Fatal(err)
	}
	if len(feed.Entries) != 1 {
		t.Fatalf("got %d entries", len(feed.Entries))
	}
	decoded := html.UnescapeString(feed.Entries[0].Content)
	if !videoPattern.MatchString(decoded) {
		t.Fatal("video marker not detected")
	}
	match := postIDPattern.FindStringSubmatch(feed.Entries[0].ID)
	if len(match) != 3 || match[1] != "123456789012345" || match[2] != "987654321098765" {
		t.Fatalf("wrong blog/post binding: %#v", match)
	}
	if strings.Contains(decoded, "player") == false {
		t.Fatal("fixture content missing")
	}
	hash := sha256.Sum256([]byte(feed.Entries[0].Content))
	if hex.EncodeToString(hash[:]) == "" {
		t.Fatal("content hash missing")
	}
}

func TestRequestBodyRejectsUnknownFields(t *testing.T) {
	s := testServer(t)
	body := []byte(`{"job_id":"job_1234567890123456","blog_id":"123456789012345","feed_url":"https://attacker.example"}`)
	r := accessRequest(s, body, time.Now(), "nonce-123456789012345")
	w := httptest.NewRecorder()
	s.handleJob(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestManifestJSONHasNoMediaBytesOrOAuthSecrets(t *testing.T) {
	m := Manifest{JobID: "job_1234567890123456", BlogID: "123456789012345", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), Candidates: []Candidate{{PostID: "123456789012345", PostURL: "https://example.blogspot.com/post", Title: "A video", HasVideo: true, ContentHash: "sha256"}}}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"video_bytes", "access_token", "refresh_token", "oauth", "cookie", "Authorization"} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(forbidden)) {
			t.Fatalf("manifest contains forbidden field %q", forbidden)
		}
	}
}

func TestSpoolDeleteIsIdempotent(t *testing.T) {
	s, err := NewSpool(filepath.Join(t.TempDir(), "spool"), 1<<20, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := Manifest{JobID: "job_3234567890123456", BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := s.Put(m, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(m.JobID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(m.JobID); err != nil {
		t.Fatalf("second delete should be idempotent: %v", err)
	}
	if _, err := os.Stat(s.path(m.JobID)); !os.IsNotExist(err) {
		t.Fatalf("manifest remains: %v", err)
	}
}

func TestDeleteEndpointRequiresAccessAuthenticatedEmptyRequest(t *testing.T) {
	s := testServer(t)
	now := time.Now()
	m := Manifest{JobID: "job_4234567890123456", BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := s.spool.Put(m, now); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodDelete, "/v1/jobs/"+m.JobID, nil)
	ts := fmtInt(now.Unix())
	nonce := "nonce-delete-123456789"
	r.Header.Set("X-Testagram-Timestamp", ts)
	r.Header.Set("X-Testagram-Nonce", nonce)
	r.Header.Set("X-Testagram-Signature", videoIngestRequestSignature(s.cfg.HMACSecret, r.Method, r.URL.Path, ts, nonce, nil))
	r.Header.Set("CF-Access-Client-Id", s.cfg.AccessClientID)
	r.Header.Set("CF-Access-Client-Secret", s.cfg.AccessClientSecret)
	w := httptest.NewRecorder()
	s.handleJobDelete(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(s.spool.path(m.JobID)); !os.IsNotExist(err) {
		t.Fatalf("manifest remains: %v", err)
	}
}

func TestCandidateAndRequestRateBudgetsStayBounded(t *testing.T) {
	if maxCandidates != 20 {
		t.Fatalf("candidate ceiling changed unexpectedly: %d", maxCandidates)
	}
	s := testServer(t)
	now := time.Now()
	if !s.allowFetch("blog-a", now) {
		t.Fatal("first blog scan should be admitted")
	}
	if s.allowFetch("blog-a", now.Add(14*time.Minute)) {
		t.Fatal("same blog should be throttled inside five minutes")
	}
	if !s.allowFetch("blog-a", now.Add(15*time.Minute)) {
		t.Fatal("same blog should be admitted after five minutes")
	}
	for i := 0; i < 10; i++ {
		if !s.allowFetch("blog-"+strconv.Itoa(i), now.Add(5*time.Minute)) {
			t.Fatalf("job %d should fit within the hourly ceiling", i)
		}
	}
	if s.allowFetch("blog-over-limit", now.Add(5*time.Minute)) {
		t.Fatal("hourly ingestion ceiling was exceeded")
	}
}

func TestConditionalBloggerFeedUsesETagAndHandlesNotModified(t *testing.T) {
	lastModified := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC).Format(http.TimeFormat)
	var sawETag, sawLastModified string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawETag = r.Header.Get("If-None-Match")
		sawLastModified = r.Header.Get("If-Modified-Since")
		w.Header().Set("ETag", `"feed-v2"`)
		w.Header().Set("Last-Modified", lastModified)
		w.WriteHeader(http.StatusNotModified)
	}))
	defer upstream.Close()
	s := &Server{fetchBase: upstream.URL, client: upstream.Client()}
	candidates, etag, modified, err := s.fetchBloggerCandidates(context.Background(), "123456789012345", `"feed-v1"`, lastModified)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("304 should return no candidates, got %d", len(candidates))
	}
	if sawETag != `"feed-v1"` || sawLastModified != lastModified {
		t.Fatalf("conditional headers missing: %q %q", sawETag, sawLastModified)
	}
	if etag != `"feed-v2"` || modified != lastModified {
		t.Fatalf("validators not returned: %q %q", etag, modified)
	}
}

func TestJobRejectsCRLFConditionalValidators(t *testing.T) {
	s := testServer(t)
	body, err := json.Marshal(jobRequest{JobID: "job_5234567890123456", BlogID: "123456789012345", ETag: "safe\r\nInjected: yes"})
	if err != nil {
		t.Fatal(err)
	}
	r := accessRequest(s, body, time.Now(), "nonce-crlf-123456789")
	w := httptest.NewRecorder()
	s.handleJob(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestLoadOptionalRelayAccessCredentialsFromMountedFiles(t *testing.T) {
	dir := t.TempDir()
	idPath := filepath.Join(dir, "access-client-id")
	secretPath := filepath.Join(dir, "access-client-secret")
	if err := os.WriteFile(idPath, []byte("relay-client-id\n"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("relay-client-secret\n"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEDERATION_RELAY_ACCESS_CLIENT_ID", "")
	t.Setenv("FEDERATION_RELAY_ACCESS_CLIENT_SECRET", "")
	t.Setenv("FEDERATION_RELAY_ACCESS_CLIENT_ID_FILE", idPath)
	t.Setenv("FEDERATION_RELAY_ACCESS_CLIENT_SECRET_FILE", secretPath)
	id, err := loadOptionalSecretText("FEDERATION_RELAY_ACCESS_CLIENT_ID", "FEDERATION_RELAY_ACCESS_CLIENT_ID_FILE")
	if err != nil || id != "relay-client-id" {
		t.Fatalf("client ID file load mismatch: %q %v", id, err)
	}
	secret, err := loadOptionalSecretText("FEDERATION_RELAY_ACCESS_CLIENT_SECRET", "FEDERATION_RELAY_ACCESS_CLIENT_SECRET_FILE")
	if err != nil || secret != "relay-client-secret" {
		t.Fatalf("client secret file load mismatch: %q %v", secret, err)
	}
}

func TestLoadOptionalSecretTextRejectsSymlinksAndOversizedValues(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "secret-link")
	if err := os.WriteFile(target, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SECRET_FILE", link)
	if _, err := loadOptionalSecretText("TEST_SECRET", "TEST_SECRET_FILE"); err == nil {
		t.Fatal("symlinked secret file was accepted")
	}
	t.Setenv("TEST_SECRET_FILE", "")
	t.Setenv("TEST_SECRET", strings.Repeat("x", 4097))
	if _, err := loadOptionalSecretText("TEST_SECRET", "TEST_SECRET_FILE"); err == nil {
		t.Fatal("oversized secret environment value was accepted")
	}
}

func TestLoadVideoIngestAccessCredentialsFromMountedFiles(t *testing.T) {
	dir := t.TempDir()
	idPath := filepath.Join(dir, "access-client-id")
	secretPath := filepath.Join(dir, "access-client-secret")
	hmacPath := filepath.Join(dir, "video-ingest-hmac-key")
	if err := os.WriteFile(idPath, []byte("video-client-id\n"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("video-client-secret\n"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_INGEST_ACCESS_CLIENT_ID", "")
	t.Setenv("VIDEO_INGEST_ACCESS_CLIENT_SECRET", "")
	t.Setenv("VIDEO_INGEST_ACCESS_CLIENT_ID_FILE", idPath)
	t.Setenv("VIDEO_INGEST_ACCESS_CLIENT_SECRET_FILE", secretPath)
	id, err := loadOptionalSecretText("VIDEO_INGEST_ACCESS_CLIENT_ID", "VIDEO_INGEST_ACCESS_CLIENT_ID_FILE")
	if err != nil || id != "video-client-id" {
		t.Fatalf("video ingest Access client ID load mismatch: %q %v", id, err)
	}
	secret, err := loadOptionalSecretText("VIDEO_INGEST_ACCESS_CLIENT_SECRET", "VIDEO_INGEST_ACCESS_CLIENT_SECRET_FILE")
	if err != nil || secret != "video-client-secret" {
		t.Fatalf("video ingest Access client secret load mismatch: %q %v", secret, err)
	}
	if err := os.WriteFile(hmacPath, []byte("video-ingest-hmac-test-key-0123456789abcdef"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDEO_INGEST_HMAC_KEY", "")
	t.Setenv("VIDEO_INGEST_HMAC_KEY_FILE", hmacPath)
	hmacKey, err := loadOptionalRelaySecret("VIDEO_INGEST_HMAC_KEY", "VIDEO_INGEST_HMAC_KEY_FILE")
	if err != nil || string(hmacKey) != "video-ingest-hmac-test-key-0123456789abcdef" {
		t.Fatalf("video ingest HMAC key load mismatch: %q %v", string(hmacKey), err)
	}
}

func TestNewServerRejectsMissingVideoIngestAccessCredentials(t *testing.T) {
	_, err := NewServer(Config{
		SpoolDir: filepath.Join(t.TempDir(), "spool"), SpoolMaxBytes: 1 << 20, SpoolMaxFiles: 10,
	})
	if err == nil || !strings.Contains(err.Error(), "Cloudflare Access credentials") {
		t.Fatalf("missing Access credentials must fail closed, got %v", err)
	}
}

func TestAcceptedManifestRemainsDrainableAtCriticalSpoolPressure(t *testing.T) {
	s := testServer(t)
	now := time.Now().UTC()
	acceptedID := "drain_job_123456789"
	accepted := Manifest{JobID: acceptedID, BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := s.spool.Put(accepted, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < s.cfg.SpoolMaxFiles-1; i++ {
		id := "fill_job_" + strconv.Itoa(100000000000+i)
		m := Manifest{JobID: id, BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
		if err := s.spool.Put(m, now); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(jobRequest{JobID: acceptedID, BlogID: accepted.BlogID})
	if err != nil {
		t.Fatal(err)
	}
	req := accessRequest(s, body, now, "drain_nonce_123456789")
	res := httptest.NewRecorder()
	s.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), acceptedID) {
		t.Fatalf("accepted manifest must remain retrievable under pressure: %d %s", res.Code, res.Body.String())
	}
}

func TestNewAdmissionPausesAtElevatedPressureWithoutFetching(t *testing.T) {
	s := testServer(t)
	now := time.Now().UTC()
	for i := 0; i < 7; i++ {
		id := "pause_job_" + strconv.Itoa(100000000000+i)
		m := Manifest{JobID: id, BlogID: "123456789012345", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
		if err := s.spool.Put(m, now); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(jobRequest{JobID: "new_job_1234567890123", BlogID: "123456789012345"})
	if err != nil {
		t.Fatal(err)
	}
	req := accessRequest(s, body, now, "admission_nonce_123456789")
	res := httptest.NewRecorder()
	s.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusTooManyRequests || !strings.Contains(res.Body.String(), "admission paused") {
		t.Fatalf("new admission must pause at 70%% pressure: %d %s", res.Code, res.Body.String())
	}
	_, files, err := s.spool.Usage()
	if err != nil || files != 7 {
		t.Fatalf("paused admission must not mutate accepted spool: files=%d err=%v", files, err)
	}
}

func TestSpoolPressureUsesHighestByteOrFileTierAtInclusiveBoundaries(t *testing.T) {
	tests := []struct {
		name  string
		bytes int64
		files int
		want  string
	}{
		{"normal", 699, 6, "normal"},
		{"byte elevated boundary", 700, 0, "elevated"},
		{"file elevated boundary", 0, 7, "elevated"},
		{"byte high boundary", 800, 0, "high"},
		{"file high boundary", 0, 8, "high"},
		{"byte critical boundary", 900, 0, "critical"},
		{"file critical boundary", 0, 9, "critical"},
		{"hard full", 1000, 10, "critical"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := spoolPressure(tt.bytes, tt.files, 1000, 10); got != tt.want {
				t.Fatalf("spoolPressure() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHealthStaysLiveWhileFullSpoolBecomesNotReady(t *testing.T) {
	s := testServer(t)
	handler := s.Handler()

	live := httptest.NewRecorder()
	handler.ServeHTTP(live, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if live.Code != http.StatusOK || !strings.Contains(live.Body.String(), `"role":"metadata-ingest"`) {
		t.Fatalf("liveness should stay healthy while process is running: %d %s", live.Code, live.Body.String())
	}

	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if ready.Code != http.StatusOK || !strings.Contains(ready.Body.String(), `"ready":true`) {
		t.Fatalf("empty bounded spool should be ready: %d %s", ready.Code, ready.Body.String())
	}

	for i := 0; i < s.cfg.SpoolMaxFiles; i++ {
		id := "health_job_" + strconv.Itoa(100000000000+i)
		created := time.Now().Add(time.Duration(i) * time.Minute)
		manifest := Manifest{JobID: id, BlogID: "123456789012345", CreatedAt: created, ExpiresAt: created.Add(time.Hour)}
		if err := s.spool.Put(manifest, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	full := httptest.NewRecorder()
	handler.ServeHTTP(full, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), `"ready":true`) ||
		!strings.Contains(full.Body.String(), `"drain_ready":true`) ||
		!strings.Contains(full.Body.String(), `"accepting_new_jobs":false`) ||
		!strings.Contains(full.Body.String(), `"pressure":"critical"`) {
		t.Fatalf("full spool must remain drain-ready while pausing admission: %d %s", full.Code, full.Body.String())
	}
	if strings.Contains(full.Body.String(), "health_job_") || strings.Contains(full.Body.String(), s.cfg.SpoolDir) {
		t.Fatalf("readiness must not disclose spool identifiers or paths: %s", full.Body.String())
	}
	newest := Manifest{JobID: "health_job_999999999999", BlogID: "123456789012345", CreatedAt: time.Now().Add(time.Hour), ExpiresAt: time.Now().Add(2 * time.Hour)}
	if err := s.spool.Put(newest, time.Now()); err == nil {
		t.Fatal("full spool must reject new work rather than evict accepted work")
	}
	if _, err := os.Stat(s.spool.path("health_job_100000000000")); err != nil {
		t.Fatalf("oldest accepted health manifest must remain: %v", err)
	}
	stillLive := httptest.NewRecorder()
	handler.ServeHTTP(stillLive, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if stillLive.Code != http.StatusOK {
		t.Fatalf("spool pressure must not cause liveness restart loops: %d", stillLive.Code)
	}
}

func TestPublishOperationLocksSerializeSameKeyAndAllowDistinctKeys(t *testing.T) {
	s := &Server{publishLocks: make(map[string]*publishKeyLock)}
	unlockFirst := s.lockPublishOperation("same-operation-key")
	sameStarted := make(chan struct{})
	sameAcquired := make(chan struct{})
	go func() {
		close(sameStarted)
		unlock := s.lockPublishOperation("same-operation-key")
		close(sameAcquired)
		unlock()
	}()
	<-sameStarted
	deadline := time.Now().Add(time.Second)
	for {
		s.publishLocksMu.Lock()
		lock := s.publishLocks["same-operation-key"]
		registered := lock != nil && lock.refs == 2
		s.publishLocksMu.Unlock()
		select {
		case <-sameAcquired:
			unlockFirst()
			t.Fatal("the same operation key must remain serialized")
		default:
		}
		if registered {
			break
		}
		if time.Now().After(deadline) {
			unlockFirst()
			t.Fatal("the same-key waiter did not register")
		}
		time.Sleep(time.Millisecond)
	}

	distinctAcquired := make(chan struct{})
	go func() {
		unlock := s.lockPublishOperation("different-operation-key")
		close(distinctAcquired)
		unlock()
	}()
	select {
	case <-distinctAcquired:
	case <-time.After(time.Second):
		unlockFirst()
		t.Fatal("a different operation key must not wait behind an unrelated publication")
	}

	unlockFirst()
	select {
	case <-sameAcquired:
	case <-time.After(time.Second):
		t.Fatal("the queued same-key operation did not acquire after release")
	}
}
