package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/media"
)

func TestIdentityEvidenceRoutesRemainUnavailableWithoutStorageConfiguration(t *testing.T) {
	router := (&service{}).routes()
	for _, item := range []struct{ method, path string }{
		{http.MethodPost, "/api/identity/sessions/00000000-0000-4000-8000-000000000001/evidence/upload-url"},
		{http.MethodPost, "/api/identity/sessions/00000000-0000-4000-8000-000000000001/evidence/submit"},
		{http.MethodGet, "/api/admin/identity/sessions/00000000-0000-4000-8000-000000000001/evidence/00000000-0000-4000-8000-000000000002"},
	} {
		req := httptest.NewRequest(item.method, item.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("identity evidence route %s %s returned %d without storage configuration; want 404",
				item.method, item.path, rec.Code)
		}
	}
}

func TestNativeAuthReadinessDoesNotRequireIdentityProvisioningSchema(t *testing.T) {
	for _, relation := range nativeAuthReadinessRelations() {
		if relation == "testagram_identity.native_registration_provisioning" {
			t.Fatal("ordinary native-auth readiness must not require the optional identity-provisioning schema")
		}
	}
	for _, required := range []string{
		"testagram_auth.identities",
		"testagram_auth.sessions",
		"testagram_auth.rate_limits",
		"testagram_auth.security_audit",
		"testagram_local.accounts",
	} {
		found := false
		for _, relation := range nativeAuthReadinessRelations() {
			if relation == required {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("native-auth readiness omitted required relation %s", required)
		}
	}
}

func TestHealthzIncludesImmutableBuildRevision(t *testing.T) {
	previous := buildRevision
	buildRevision = "0123456789abcdef0123456789abcdef01234567"
	defer func() { buildRevision = previous }()

	s := &service{}
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	want := `{"ok":true,"service":"testagram-api","revision":"0123456789abcdef0123456789abcdef01234567"}`
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("healthz: status=%d body=%q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Testagram-Service"); got != "testagram-api" {
		t.Fatalf("healthz service header = %q, want testagram-api", got)
	}
	if got := w.Header().Get("X-Testagram-Revision"); got != buildRevision {
		t.Fatalf("healthz revision header = %q, want %q", got, buildRevision)
	}
}

func TestBuildRevisionRejectsUnpinnedValues(t *testing.T) {
	previous := buildRevision
	defer func() { buildRevision = previous }()
	for _, value := range []string{"", "unknown", "main", "0123456789ABCDEF0123456789ABCDEF01234567", "0123456789abcdef0123456789abcdef0123456g"} {
		buildRevision = value
		if got := normalizedBuildRevision(); got != "unknown" {
			t.Errorf("normalizedBuildRevision(%q) = %q, want unknown", value, got)
		}
	}
}

func TestPublicReplicationProjectionValidatesIdentityAndRequiresDatabase(t *testing.T) {
	s := &service{}
	handler := s.routes()

	bad := httptest.NewRecorder()
	handler.ServeHTTP(bad, httptest.NewRequest(http.MethodGet, "/api/replication/public/unknown/post/post-123", nil))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid projection origin status = %d, want %d", bad.Code, http.StatusBadRequest)
	}

	unavailable := httptest.NewRecorder()
	handler.ServeHTTP(unavailable, httptest.NewRequest(http.MethodGet, "/api/replication/public/testagram-vps/post/post-123", nil))
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("projection read without database status = %d, want %d", unavailable.Code, http.StatusServiceUnavailable)
	}
	if got := normalizedRoute("/api/replication/public/testagram-vps/post/post-123"); got != "/api/replication/public/{origin}/{entity_type}/{entity_id}" {
		t.Fatalf("projection route metric label = %q", got)
	}
}

func TestReadyzFailsClosedWithoutDatabase(t *testing.T) {
	s := &service{}
	r := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()
	s.internalRoutes().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("private readyz status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestPublicRoutesDoNotExposeInternalReadinessOrMetrics(t *testing.T) {
	s := &service{}
	for _, path := range []string{"/readyz", "/metrics"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("public %s status = %d, want %d", path, w.Code, http.StatusNotFound)
		}
	}
}

func TestMetricsCountsRequests(t *testing.T) {
	s := &service{}
	public := s.routes()
	internal := s.internalRoutes()
	for _, request := range []struct {
		handler http.Handler
		path    string
	}{
		{public, "/healthz"}, {internal, "/metrics"}, {internal, "/metrics"},
	} {
		r := httptest.NewRequest(http.MethodGet, request.path, nil)
		w := httptest.NewRecorder()
		request.handler.ServeHTTP(w, r)
		if request.path == "/metrics" && w.Code != http.StatusOK {
			t.Fatalf("private metrics status = %d, want %d", w.Code, http.StatusOK)
		}
		if request.path == "/metrics" && !strings.Contains(w.Body.String(), "testagram_http_requests_total") {
			t.Fatalf("private metrics body missing request counter: %q", w.Body.String())
		}
	}
	if got := s.requests.Load(); got != 3 {
		t.Fatalf("request counter = %d, want 3", got)
	}
}

func TestCapabilityWriteRateLimitsFailClosedWhenPostgresIsUnavailable(t *testing.T) {
	t.Setenv("ALLOWED_ORIGINS", "https://testagram.site")
	request := httptest.NewRequest(http.MethodPost, "/api/capability", strings.NewReader(`{"capability":"testagram.wallet.mpesa.stk_push","input":{}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer testagram-user-session")
	request.Header.Set("Origin", "https://testagram.site")
	response := httptest.NewRecorder()
	(&service{}).routes().ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("write capability without rate-limit database returned %d, want %d: %s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "CAPABILITY_RATE_LIMIT_UNAVAILABLE") {
		t.Fatalf("missing explicit rate-limit failure code: %s", response.Body.String())
	}
}

func TestCapabilityWriteClassificationUsesReadAllowlist(t *testing.T) {
	for _, capability := range []string{
		"testagram.wallet.mpesa.stk_push",
		"testagram.calls.end",
		"testagram.messages.react",
		"testagram.notifications.mark_read",
		"testagram.audio_spaces.superchat",
		"testagram.profile.update",
		"testagram.unknown.future_operation",
	} {
		if !isWriteCapability(capability) {
			t.Errorf("%q must receive the stricter write rate limit", capability)
		}
	}
	for _, capability := range []string{
		"testagram.capabilities.list",
		"testagram.health.read",
		"testagram.search.unified",
		"testagram.conversations.list",
		"testagram.wallet.mpesa.status",
		"testagram.audio_spaces.list_live",
	} {
		if isWriteCapability(capability) {
			t.Errorf("%q must receive the read rate limit", capability)
		}
	}
}

func TestCapabilityRequiresBearerForPrivateCalls(t *testing.T) {
	s := &service{}
	r := httptest.NewRequest(http.MethodPost, "/api/capability", strings.NewReader(`{"capability":"testagram.posts.create","input":{"content":"hello"}}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("private capability status = %d, want %d: %s", w.Code, http.StatusUnauthorized, w.Body.String())
	}
}

func TestCapabilityDoesNotFallbackToExternalGateway(t *testing.T) {
	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		http.Error(w, "legacy upstream must not be called", http.StatusInternalServerError)
	}))
	defer upstream.Close()

	request := httptest.NewRequest(http.MethodPost, "/api/capability", strings.NewReader(`{"capability":"testagram.posts.create","input":{"content":"hello"}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer user-session-token")
	request.Header.Set("Origin", "https://testagram.site")
	response := httptest.NewRecorder()
	(&service{upstream: upstream.Client()}).routes().ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("write capability without a rate-limit store status = %d, want %d: %s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("legacy upstream was called %d times", upstreamCalls)
	}
	if !strings.Contains(response.Body.String(), "CAPABILITY_RATE_LIMIT_UNAVAILABLE") {
		t.Fatalf("expected explicit write-rate-limit fail-closed response, got %s", response.Body.String())
	}
}

func TestCapabilityGatewayRejectsUntrustedOrigin(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/capability", strings.NewReader(`{"capability":"testagram.health.read","input":{}}`))
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	(&service{}).routes().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("untrusted origin status = %d, want %d", w.Code, http.StatusForbidden)
	}
}

func testMediaSigner(t *testing.T) *media.Signer {
	t.Helper()
	signer, err := media.NewSigner(media.Config{
		Endpoint: "https://media.testagram.site", SigningHost: "object-storage:9000",
		AccessKey: "test-access", SecretKey: "test-secret", Region: "us-east-1",
		PrivateBucket: "private-media", PublicBucket: "public-media",
	})
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestMediaUploadIntentRequiresAuthenticatedUser(t *testing.T) {
	s := &service{media: testMediaSigner(t)}
	r := httptest.NewRequest(http.MethodPost, "/api/media/upload-intent", strings.NewReader("{\"content_type\":\"image/png\",\"visibility\":\"private\",\"size_bytes\":100}"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestMediaUploadIntentFailsClosedWithoutIdentityDatabase(t *testing.T) {
	s := &service{media: testMediaSigner(t)}
	r := httptest.NewRequest(http.MethodPost, "/api/media/upload-intent", strings.NewReader("{\"content_type\":\"image/png\",\"visibility\":\"private\",\"size_bytes\":1024}"))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer external-provider-token")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want=%d body=%s", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "AUTH_BACKEND_UNAVAILABLE") {
		t.Fatalf("expected fail-closed identity database error, got %s", w.Body.String())
	}
}

func TestPrivateMediaDownloadURLFailsClosedWithoutIdentityDatabase(t *testing.T) {
	s := &service{media: testMediaSigner(t)}
	r := httptest.NewRequest(http.MethodPost, "/api/media/private-download-url", strings.NewReader(`{"key":"users/user-123/0123456789abcdef0123456789abcdef"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer external-provider-token")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want=%d body=%s", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "AUTH_BACKEND_UNAVAILABLE") {
		t.Fatalf("expected fail-closed identity database error, got %s", w.Body.String())
	}
}

func TestMediaQuarantineIsPrivateAndRequiresOperatorToken(t *testing.T) {
	t.Setenv("MEDIA_MODERATION_TOKEN", "")
	newRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/internal/media/quarantine", strings.NewReader(`{"key":"users/user-123/0123456789abcdef0123456789abcdef","reason":"policy violation"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Testagram-Moderator-ID", "moderator-1")
		return r
	}
	s := &service{}
	publicResponse := httptest.NewRecorder()
	s.routes().ServeHTTP(publicResponse, newRequest())
	if publicResponse.Code != http.StatusNotFound {
		t.Fatalf("public listener status=%d want=%d body=%s", publicResponse.Code, http.StatusNotFound, publicResponse.Body.String())
	}

	privateResponse := httptest.NewRecorder()
	s.internalRoutes().ServeHTTP(privateResponse, newRequest())
	if privateResponse.Code != http.StatusUnauthorized {
		t.Fatalf("private listener status=%d want=%d body=%s", privateResponse.Code, http.StatusUnauthorized, privateResponse.Body.String())
	}
	if !strings.Contains(privateResponse.Body.String(), "MODERATION_UNAUTHORIZED") {
		t.Fatalf("expected moderation authorization error, got %s", privateResponse.Body.String())
	}
}

func TestMediaDeleteFailsClosedWithoutStorageOrMetadata(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/media/delete", strings.NewReader(`{"key":"users/user-123/0123456789abcdef0123456789abcdef"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	(&service{}).routes().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want=%d body=%s", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
}

func TestMediaAttachFailsClosedWithoutMetadataDatabase(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/media/attach", strings.NewReader(`{"key":"users/user-123/0123456789abcdef0123456789abcdef","post_id":"post-123"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	(&service{}).routes().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want=%d body=%s", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "MEDIA_METADATA_UNAVAILABLE") {
		t.Fatalf("expected fail-closed metadata error, got %s", w.Body.String())
	}
}

func TestPublicMediaURLUsesCanonicalCDNPrefix(t *testing.T) {
	t.Setenv("MEDIA_PUBLIC_BASE_URL", "https://media.example.test/v1/")
	got := publicMediaURL("users/user-123/0123456789abcdef0123456789abcdef")
	want := "https://media.example.test/v1/users/user-123/0123456789abcdef0123456789abcdef"
	if got != want {
		t.Fatalf("publicMediaURL()=%q want=%q", got, want)
	}
	t.Setenv("MEDIA_PUBLIC_BASE_URL", "https://media.example.test/v1?cache=1")
	if got := publicMediaURL("users/user-123/0123456789abcdef0123456789abcdef"); got != "" {
		t.Fatalf("publicMediaURL accepted a query-bearing base URL: %q", got)
	}
}

func TestSanitizeOriginalName(t *testing.T) {
	cases := []struct {
		name string
		want string
		bad  bool
	}{
		{name: "folder/render.png", want: "render.png"},
		{name: "  photo.webp  ", want: "photo.webp"},
		{name: "", want: "upload"},
		{name: "../", bad: true},
		{name: "bad\nname.jpg", bad: true},
		{name: "bad\x00name.jpg", bad: true},
	}
	for _, tc := range cases {
		got, err := sanitizeOriginalName(tc.name)
		if tc.bad {
			if err == nil {
				t.Errorf("sanitizeOriginalName(%q) = %q, want error", tc.name, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("sanitizeOriginalName(%q) = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestMediaAttachmentRequiresAudienceParityAndEligibleAuthor(t *testing.T) {
	cases := []struct {
		name            string
		assetVisibility string
		postVisibility  string
		accountStatus   string
		protected       bool
		want            bool
	}{
		{name: "public media on public post", assetVisibility: "public", postVisibility: "public", accountStatus: "active", want: true},
		{name: "private media on followers post", assetVisibility: "private", postVisibility: "followers", accountStatus: "active", want: true},
		{name: "private media on private post", assetVisibility: "private", postVisibility: "private", accountStatus: "active", want: true},
		{name: "public media on followers post", assetVisibility: "public", postVisibility: "followers", accountStatus: "active", want: false},
		{name: "private media on public post", assetVisibility: "private", postVisibility: "public", accountStatus: "active", want: false},
		{name: "protected account public post", assetVisibility: "public", postVisibility: "public", accountStatus: "active", protected: true, want: false},
		{name: "protected account followers post", assetVisibility: "private", postVisibility: "followers", accountStatus: "active", protected: true, want: true},
		{name: "suspended account", assetVisibility: "public", postVisibility: "public", accountStatus: "suspended", want: false},
		{name: "disabled account", assetVisibility: "private", postVisibility: "private", accountStatus: "disabled", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mediaCanAttachToPost(tc.assetVisibility, tc.postVisibility, tc.accountStatus, tc.protected); got != tc.want {
				t.Fatalf("mediaCanAttachToPost(%q, %q, %q, %v) = %v, want %v",
					tc.assetVisibility, tc.postVisibility, tc.accountStatus, tc.protected, got, tc.want)
			}
			if got := mediaVisibilityMatchesPost(tc.assetVisibility, tc.postVisibility, tc.protected); got != tc.want && tc.accountStatus == "active" {
				t.Fatalf("mediaVisibilityMatchesPost(%q, %q, %v) = %v, want %v",
					tc.assetVisibility, tc.postVisibility, tc.protected, got, tc.want)
			}
		})
	}
}

func TestProductPostMediaTypeMatchesDatabaseConstraint(t *testing.T) {
	cases := []struct {
		contentType string
		want        string
		ok          bool
	}{
		{contentType: "image/jpeg", want: "image", ok: true},
		{contentType: "image/gif; charset=binary", want: "image", ok: true},
		{contentType: "video/mp4", want: "video", ok: true},
		{contentType: "audio/ogg", ok: false},
		{contentType: "application/pdf", ok: false},
		{contentType: "application/octet-stream", ok: false},
		{contentType: "", ok: false},
	}
	for _, tc := range cases {
		got, ok := productPostMediaType(tc.contentType)
		if got != tc.want || ok != tc.ok {
			t.Errorf("productPostMediaType(%q) = (%q, %v), want (%q, %v)", tc.contentType, got, ok, tc.want, tc.ok)
		}
	}
}

func TestProductPostMediaSizeMatchesDatabaseConstraint(t *testing.T) {
	if maxProductPostMediaBytes != 20<<20 {
		t.Fatalf("max product post media bytes=%d, want %d", maxProductPostMediaBytes, 20<<20)
	}
}

func TestDecodeSingleJSON(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "object", body: `{"capability":"testagram.health.read"}`},
		{name: "leading and trailing whitespace", body: " \n {\"ok\":true} \t\n"},
		{name: "second JSON value", body: `{"ok":true} {"admin":true}`, wantErr: true},
		{name: "trailing garbage", body: `{"ok":true} nope`, wantErr: true},
		{name: "empty", body: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			err := decodeSingleJSON(strings.NewReader(tc.body), &got)
			if (err != nil) != tc.wantErr {
				t.Fatalf("decodeSingleJSON() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestMetricsExposeRouteStatusAndLatencyWithoutRawPathLabels(t *testing.T) {
	s := &service{}
	public := s.routes()
	internal := s.internalRoutes()

	for _, request := range []struct {
		handler http.Handler
		path    string
	}{
		{internal, "/readyz"},
		{public, "/unknown/private-user-id"},
	} {
		r := httptest.NewRequest(http.MethodGet, request.path, nil)
		w := httptest.NewRecorder()
		request.handler.ServeHTTP(w, r)
	}

	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w := httptest.NewRecorder()
	internal.ServeHTTP(w, r)
	r = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w = httptest.NewRecorder()
	internal.ServeHTTP(w, r)

	body := w.Body.String()
	for _, want := range []string{
		"testagram_http_requests_by_route_total{method=\"GET\",route=\"/readyz\",status=\"503\"} 1",
		"testagram_http_request_duration_seconds_bucket{method=\"GET\",route=\"/readyz\",le=\"+Inf\"} 1",
		"testagram_http_request_duration_seconds_count{method=\"GET\",route=\"/readyz\"} 1",
		"route=\"unmatched\",status=\"404\"",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "/unknown/private-user-id") {
		t.Fatal("metrics leaked raw request path into a label")
	}
}

func TestCapabilityGroupLabelsAreBounded(t *testing.T) {
	cases := map[string]string{
		"testagram.search.unified":           "search",
		"testagram.feed.home":                "feed",
		"testagram.media.upload":             "media",
		"testagram.auth.session":             "auth",
		"testagram.notifications.list":       "notifications",
		"testagram.federation.inbox":         "federation",
		"arbitrary-user-supplied-capability": "other",
	}
	for input, want := range cases {
		if got := capabilityGroup(input); got != want {
			t.Errorf("capabilityGroup(%q) = %q, want %q", input, got, want)
		}
	}
	if got := capabilityGroup("testagram.search.user-generated-suffix-123"); got != "search" {
		t.Fatalf("user-generated suffix must map to a fixed group, got %q", got)
	}
}

func TestMediaUploadGatewayPreflightAllowsConfiguredOrigin(t *testing.T) {
	r := httptest.NewRequest(http.MethodOptions, "/api/media/upload?key=users/user-123/0123456789abcdef0123456789abcdef", nil)
	r.Header.Set("Origin", "https://testagram.site")
	r.Header.Set("Access-Control-Request-Method", "PUT")
	r.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
	w := httptest.NewRecorder()

	(&service{}).routes().ServeHTTP(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("upload preflight status = %d, want %d: %s", w.Code, http.StatusNoContent, w.Body.String())
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://testagram.site" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want configured origin", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "PUT") || !strings.Contains(got, "OPTIONS") {
		t.Fatalf("Access-Control-Allow-Methods = %q, want PUT and OPTIONS", got)
	}
	allowedHeaders := strings.ToLower(w.Header().Get("Access-Control-Allow-Headers"))
	if !strings.Contains(allowedHeaders, "authorization") || !strings.Contains(allowedHeaders, "content-type") || !strings.Contains(allowedHeaders, "idempotency-key") {
		t.Fatalf("Access-Control-Allow-Headers = %q, want authorization, content-type and idempotency-key", allowedHeaders)
	}
}

func TestUpstreamFailureOutcome(t *testing.T) {
	if got := upstreamFailureOutcome(context.DeadlineExceeded, context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("deadline outcome = %q, want timeout", got)
	}
	if got := upstreamFailureOutcome(errors.New("connection reset"), nil); got != "transport_error" {
		t.Fatalf("transport outcome = %q, want transport_error", got)
	}
}

func TestUpstreamMetricLabelsAreBounded(t *testing.T) {
	s := &service{}
	s.recordUpstream("user-controlled-search-group", "user-controlled-outcome", 999, time.Second)
	body := s.metricsText()
	for _, want := range []string{
		`testagram_upstream_requests_total{group="other",outcome="transport_error"} 1`,
		`testagram_upstream_request_duration_seconds_count{group="other"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("upstream metrics missing %q in:\\n%s", want, body)
		}
	}
	if strings.Contains(body, "user-controlled-search-group") || strings.Contains(body, "user-controlled-outcome") {
		t.Fatal("upstream metrics must not expose arbitrary label values")
	}
}

func TestUnifiedSearchRPCBodyBoundsAndMapsInput(t *testing.T) {
	body, err := unifiedSearchRPCBody(map[string]any{
		"q": "kenya", "kind": "hashtags", "limit": float64(20), "offset": float64(40), "sort": "latest",
	})
	if err != nil {
		t.Fatalf("unifiedSearchRPCBody returned error: %v", err)
	}
	if body["p_q"] != "kenya" || body["p_kind"] != "hashtags" || body["p_sort"] != "latest" {
		t.Fatalf("unexpected mapped search parameters: %#v", body)
	}
	if body["p_limit"] != 20 || body["p_offset"] != 40 {
		t.Fatalf("unexpected bounded page values: %#v", body)
	}
}

func TestUnifiedSearchRPCBodyRejectsUnboundedInput(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
	}{
		{name: "query too long", input: map[string]any{"q": strings.Repeat("x", 513)}},
		{name: "unsupported kind", input: map[string]any{"kind": "secrets"}},
		{name: "limit zero", input: map[string]any{"limit": float64(0)}},
		{name: "limit too large", input: map[string]any{"limit": float64(101)}},
		{name: "negative offset", input: map[string]any{"offset": float64(-1)}},
		{name: "offset too large", input: map[string]any{"offset": float64(100001)}},
		{name: "unsupported sort", input: map[string]any{"sort": "arbitrary-column"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := unifiedSearchRPCBody(tt.input); err == nil {
				t.Fatal("expected invalid search input to be rejected")
			}
		})
	}
}

func TestParseFollowingOnly(t *testing.T) {
	for _, tc := range []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"", false, false}, {"true", true, false}, {"false", false, false}, {"TRUE", true, false}, {"not-a-bool", false, true},
	} {
		got, err := parseFollowingOnly(tc.input)
		if (err != nil) != tc.wantErr || (err == nil && got != tc.want) {
			t.Fatalf("parseFollowingOnly(%q) = %v, %v; want %v, error=%v", tc.input, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestHomeFeedRequiresAuthenticatedSession(t *testing.T) {
	s := &service{}
	r := httptest.NewRequest(http.MethodGet, "/api/feed/home?limit=20", nil)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("home feed status = %d, want %d: %s", w.Code, http.StatusUnauthorized, w.Body.String())
	}
}

func TestHomeFeedCursorRoundTripAndValidation(t *testing.T) {
	cursor := homeFeedCursor{CreatedAt: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC), ID: "123e4567-e89b-42d3-a456-426614174000"}
	decoded, err := decodeHomeFeedCursor(encodeHomeFeedCursor(cursor))
	if err != nil {
		t.Fatal(err)
	}
	if !decoded.CreatedAt.Equal(cursor.CreatedAt) || decoded.ID != cursor.ID {
		t.Fatalf("cursor round trip mismatch: %#v", decoded)
	}
	if _, err := decodeHomeFeedCursor("not-a-cursor"); err == nil {
		t.Fatal("expected invalid cursor rejection")
	}
}

func TestHomeFeedCursorSupportsProtocolNativeIdentifiers(t *testing.T) {
	at := homeFeedCursor{CreatedAt: time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC), Source: homeFeedSourceActivityPub, ID: "https://mastodon.example/objects/01ABC"}
	decoded, err := decodeHomeFeedCursor(encodeHomeFeedCursor(at))
	if err != nil || decoded.Source != homeFeedSourceActivityPub || decoded.ID != at.ID {
		t.Fatalf("ActivityPub cursor round trip = %#v, %v", decoded, err)
	}
	bluesky := homeFeedCursor{CreatedAt: at.CreatedAt, Source: homeFeedSourceBluesky, ID: "at://did:plc:222222222222222222222222/app.bsky.feed.post/3lxyz"}
	decoded, err = decodeHomeFeedCursor(encodeHomeFeedCursor(bluesky))
	if err != nil || decoded.Source != homeFeedSourceBluesky || decoded.ID != bluesky.ID {
		t.Fatalf("Bluesky cursor round trip = %#v, %v", decoded, err)
	}
	invalid := []homeFeedCursor{
		{CreatedAt: at.CreatedAt, Source: homeFeedSourceNative, ID: at.ID},
		{CreatedAt: at.CreatedAt, Source: homeFeedSourceActivityPub, ID: "http://mastodon.example/objects/1"},
		{CreatedAt: at.CreatedAt, Source: homeFeedSourceBluesky, ID: "at://did:plc:invalid/app.bsky.feed.post/rkey"},
		{CreatedAt: at.CreatedAt, Source: "unknown", ID: "https://example.test/1"},
	}
	for _, cursor := range invalid {
		if _, err := decodeHomeFeedCursor(encodeHomeFeedCursor(cursor)); err == nil {
			t.Fatalf("expected invalid source cursor rejection: %#v", cursor)
		}
	}
}

func TestHomeFeedCursorPreservesRankedWindowAndPerSourcePositions(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	cursor := homeFeedCursor{
		Sources: []homeFeedSourcePosition{
			{Source: homeFeedSourceNative, CreatedAt: now, ID: "123e4567-e89b-42d3-a456-426614174000"},
			{Source: homeFeedSourceActivityPub, Cursor: "opaque-ap-cursor"},
			{Source: homeFeedSourceBluesky, Identity: "did:plc:222222222222222222222222", Cursor: "opaque-at-cursor"},
		},
		Pending: []homeFeedPendingIdentity{
			{Source: homeFeedSourceBluesky, ID: "at://did:plc:222222222222222222222222/app.bsky.feed.post/3lxyz", CreatedAt: now},
			{Source: homeFeedSourceActivityPub, ID: "https://mastodon.example/objects/01ABC", CreatedAt: now.Add(-time.Minute)},
		},
	}
	decoded, err := decodeHomeFeedCursor(encodeHomeFeedCursor(cursor))
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.Sources) != 3 || len(decoded.Pending) != 2 || decoded.Pending[0].ID != cursor.Pending[0].ID {
		t.Fatalf("source positions or ranked pending order were not preserved: %#v", decoded)
	}
	duplicatePending := cursor
	duplicatePending.Pending = append(append([]homeFeedPendingIdentity(nil), cursor.Pending...), cursor.Pending[0])
	if _, err := decodeHomeFeedCursor(encodeHomeFeedCursor(duplicatePending)); err == nil {
		t.Fatal("expected duplicate pending identity rejection")
	}
}

func TestPublicHomeFeedIsAnonymousButRequiresCanonicalStore(t *testing.T) {
	s := &service{}
	r := httptest.NewRequest(http.MethodGet, "/api/feed/public?limit=12", nil)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("public feed without database status = %d, want %d: %s", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
	if strings.Contains(strings.ToLower(w.Body.String()), "authentication") {
		t.Fatalf("public feed unexpectedly requires authentication: %s", w.Body.String())
	}
}

func TestPublicHomeFeedRejectsInvalidLimit(t *testing.T) {
	s := &service{}
	r := httptest.NewRequest(http.MethodGet, "/api/feed/public?limit=1000", nil)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("public feed invalid limit status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
	}
}

func TestNormalizedRouteDoesNotExposeRetiredIdentityLink(t *testing.T) {
	if got := normalizedRoute("/api/identity/link"); got != "unmatched" {
		t.Fatalf("retired identity route normalized to %q, want unmatched", got)
	}
	if got := normalizedRoute("/api/media/list"); got != "/api/media/list" {
		t.Fatalf("media route normalized to %q, want /api/media/list", got)
	}
}

func TestCurrentUserProfileRouteIsRegisteredAndUsesCanonicalSessionIdentity(t *testing.T) {
	s := &service{}
	handler := s.routes()

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/me/profile", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("current profile route without database status = %d, want %d; body=%s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
	if got := normalizedRoute("/api/me/profile"); got != "/api/me/profile" {
		t.Fatalf("current profile route metric label = %q", got)
	}

	preflight := httptest.NewRecorder()
	handler.ServeHTTP(preflight, httptest.NewRequest(http.MethodOptions, "/api/me/profile", nil))
	if preflight.Code != http.StatusNoContent {
		t.Fatalf("current profile preflight status = %d, want %d", preflight.Code, http.StatusNoContent)
	}
}

func TestRemoteAuthorIdentityIsProtocolSpecific(t *testing.T) {
	valid := []struct {
		protocol string
		identity string
	}{
		{"activitypub", "https://mastodon.example/users/alice"},
		{"bluesky", "did:plc:222222222222222222222222"},
		{"bluesky", "did:web:alice.example"},
	}
	for _, item := range valid {
		if !validRemoteAuthorIdentity(item.protocol, item.identity) {
			t.Errorf("expected %s identity %q to be valid", item.protocol, item.identity)
		}
	}
	invalid := []struct {
		protocol string
		identity string
	}{
		{"activitypub", "http://mastodon.example/users/alice"},
		{"activitypub", "https://user:password@mastodon.example/users/alice"},
		{"activitypub", "https://mastodon.example/users/alice?x=1"},
		{"bluesky", "alice.bsky.social"},
		{"bluesky", "at://did:plc:222222222222222222222222/app.bsky.feed.post/3lxyz"},
		{"unknown", "https://mastodon.example/users/alice"},
	}
	for _, item := range invalid {
		if validRemoteAuthorIdentity(item.protocol, item.identity) {
			t.Errorf("expected %s identity %q to be rejected", item.protocol, item.identity)
		}
	}
}

func TestRemoteAuthorSubscriptionRoutesAreRegistered(t *testing.T) {
	s := &service{}
	handler := s.routes()
	for _, request := range []struct {
		method string
		path   string
	}{
		{http.MethodOptions, "/api/federation/subscriptions"},
		{http.MethodGet, "/api/federation/subscriptions"},
		{http.MethodPost, "/api/federation/subscriptions"},
		{http.MethodDelete, "/api/federation/subscriptions/123e4567-e89b-42d3-a456-426614174000"},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(request.method, request.path, nil))
		if response.Code == http.StatusNotFound {
			t.Errorf("route %s %s was not registered", request.method, request.path)
		}
	}
}

func TestSocialAccountSuggestionsFailsClosedWithoutDatabase(t *testing.T) {
	s := &service{}
	request := httptest.NewRequest(http.MethodGet, "/api/social/suggestions?limit=8", nil)
	response := httptest.NewRecorder()
	s.routes().ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("suggestions status = %d, want %d: %s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
	if got := normalizedRoute("/api/social/suggestions"); got != "/api/social/{route}" {
		t.Fatalf("suggestions route metric label = %q", got)
	}
}
