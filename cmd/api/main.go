package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/algorithmclient"
	"github.com/Trendyzima/Testagram-backend-/internal/datacentreclient"
	"github.com/Trendyzima/Testagram-backend-/internal/federationclient"
	"github.com/Trendyzima/Testagram-backend-/internal/federationoutbox"
	"github.com/Trendyzima/Testagram-backend-/internal/media"
	"github.com/Trendyzima/Testagram-backend-/internal/mediaassertion"
	"github.com/Trendyzima/Testagram-backend-/internal/platformclient"
	"github.com/Trendyzima/Testagram-backend-/internal/replication"
	"github.com/Trendyzima/Testagram-backend-/internal/videoclient"
	"github.com/Trendyzima/Testagram-backend-/internal/virtualstorage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxCapabilityBody = 64 << 10

// buildRevision is injected by the production Docker build. Public health
// responses expose only this non-secret source identifier.
var buildRevision = "unknown"

func normalizedBuildRevision() string {
	value := strings.TrimSpace(buildRevision)
	if len(value) != 40 {
		return "unknown"
	}
	for _, char := range value {
		if !(char >= '0' && char <= '9') && !(char >= 'a' && char <= 'f') {
			return "unknown"
		}
	}
	return value
}

type requestMetric struct {
	count         uint64
	durationNanos uint64
	buckets       [6]uint64
	statuses      map[int]uint64
}

type upstreamMetric struct {
	count         uint64
	durationNanos uint64
	buckets       [6]uint64
	outcomes      map[string]uint64
	statuses      map[int]uint64
}

type service struct {
	db                         *pgxpool.Pool
	edgeRecoveryReadinessToken string
	authEmailSender            func(context.Context, string, string, string) error
	mailSender                 func(context.Context, queuedMail) (string, error)
	moderation                 socialContentModeration
	metricsMu                  sync.Mutex
	routeMetrics               map[string]*requestMetric
	capabilityMetrics          map[string]*requestMetric
	upstreamMetrics            map[string]*upstreamMetric
	requests                   atomic.Uint64
	rateLimited                atomic.Uint64
	capabilityRateLimitErrors  atomic.Uint64
	algorithmRequests          atomic.Uint64
	algorithmFailures          atomic.Uint64
	federationInternalToken    string
	federationOutbox           *federationoutbox.Store
	federationClient           *federationclient.Client
	federationPublicBaseURL    string
	upstream                   *http.Client
	media                      *media.Signer
	mediaIntentFactory         *media.IntentFactory
	dataCentreMedia            *datacentreclient.Client
	platformAPI                *platformclient.Client
	videoService               *videoclient.Client
	identityEvidenceMedia      identityEvidenceMediaClient
	// Explicit operator policy gate; the handler still requires live PostgreSQL and Admin Console readiness on every request.
	identityReviewWebAuthnReady         bool
	identityReviewWebAuthnPrerequisites func(context.Context) bool
	freshMediaEnabled                   bool
	cdnMediaAssertions                  *mediaassertion.Issuer
	cdnMediaBaseURL                     string
	cdnOriginAuthToken                  string
	cdnPurger                           *cdnPurger
	freshMediaInternalToken             string
	videoMediaInternalToken             string
	virtualStorage                      *virtualstorage.Manager
	mediaReplicator                     *virtualstorage.Replicator
	algorithm                           *algorithmclient.Client
	replicationReceiver                 http.Handler
}

type capabilityRequest struct {
	Capability string         `json:"capability"`
	Input      map[string]any `json:"input"`
}

func env(name, fallback string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	return value
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

type capabilityMetricWriter struct {
	statusRecorder
	group string
}

func unifiedSearchRPCBody(input map[string]any) (map[string]any, error) {
	q, _ := input["q"].(string)
	if len(q) > 512 {
		return nil, errors.New("search query exceeds 512 characters")
	}
	kind, _ := input["kind"].(string)
	if kind == "" {
		kind = "all"
	}
	switch kind {
	case "all", "people", "posts", "hashtags", "threads", "communities", "fediverse", "media", "latest", "top", "instances":
	default:
		return nil, errors.New("unsupported search kind")
	}
	readBoundedInt := func(key string, fallback, min, max int) (int, error) {
		value, ok := input[key]
		if !ok || value == nil {
			return fallback, nil
		}
		parsed, err := strconv.Atoi(fmt.Sprint(value))
		if err != nil || parsed < min || parsed > max {
			return 0, fmt.Errorf("%s must be between %d and %d", key, min, max)
		}
		return parsed, nil
	}
	limit, err := readBoundedInt("limit", 40, 1, 100)
	if err != nil {
		return nil, err
	}
	offset, err := readBoundedInt("offset", 0, 0, 100000)
	if err != nil {
		return nil, err
	}
	sortMode, _ := input["sort"].(string)
	if sortMode == "" {
		sortMode = "relevance"
	}
	switch sortMode {
	case "relevance", "latest", "most_liked", "most_viewed":
	default:
		return nil, errors.New("unsupported search sort")
	}
	return map[string]any{
		"p_q": q, "p_kind": kind, "p_limit": limit, "p_offset": offset, "p_sort": sortMode,
	}, nil
}

func capabilityGroup(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(name, "search"):
		return "search"
	case strings.Contains(name, "feed"):
		return "feed"
	case strings.Contains(name, "media"):
		return "media"
	case strings.Contains(name, "auth"), strings.Contains(name, "session"):
		return "auth"
	case strings.Contains(name, "notification"):
		return "notifications"
	case strings.Contains(name, "federat"):
		return "federation"
	default:
		return "other"
	}
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusRecorder) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func normalizedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodHead:
		return method
	default:
		return "OTHER"
	}
}

var requestDurationBounds = [...]time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
	5 * time.Second,
}

func (s *service) recordCapability(group string, status int, elapsed time.Duration) {
	if group == "" {
		group = "other"
	}
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	if s.capabilityMetrics == nil {
		s.capabilityMetrics = make(map[string]*requestMetric)
	}
	m := s.capabilityMetrics[group]
	if m == nil {
		m = &requestMetric{statuses: make(map[int]uint64)}
		s.capabilityMetrics[group] = m
	}
	m.count++
	if elapsed > 0 {
		m.durationNanos += uint64(elapsed)
	}
	for i, bound := range requestDurationBounds {
		if elapsed <= bound {
			m.buckets[i]++
		}
	}
	m.statuses[status]++
}

func upstreamFailureOutcome(requestErr, contextErr error) string {
	if errors.Is(requestErr, context.DeadlineExceeded) || errors.Is(contextErr, context.DeadlineExceeded) {
		return "timeout"
	}
	return "transport_error"
}

func upstreamBodyFailureOutcome(readErr, contextErr error, oversized bool) string {
	if errors.Is(readErr, context.DeadlineExceeded) || errors.Is(contextErr, context.DeadlineExceeded) {
		return "timeout"
	}
	if readErr != nil || oversized {
		return "invalid_response"
	}
	return "success"
}

func (s *service) recordUpstream(group, outcome string, status int, elapsed time.Duration) {
	switch group {
	case "search", "feed", "media", "auth", "notifications", "federation":
	default:
		group = "other"
	}
	switch outcome {
	case "success", "timeout", "transport_error", "invalid_response", "upstream_4xx", "upstream_5xx":
	default:
		outcome = "transport_error"
	}
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	if s.upstreamMetrics == nil {
		s.upstreamMetrics = make(map[string]*upstreamMetric)
	}
	m := s.upstreamMetrics[group]
	if m == nil {
		m = &upstreamMetric{outcomes: make(map[string]uint64), statuses: make(map[int]uint64)}
		s.upstreamMetrics[group] = m
	}
	m.count++
	m.outcomes[outcome]++
	if status >= 100 && status <= 599 {
		m.statuses[status]++
	}
	if elapsed > 0 {
		m.durationNanos += uint64(elapsed)
	}
	for i, bound := range requestDurationBounds {
		if elapsed <= bound {
			m.buckets[i]++
		}
	}
}

func (s *service) recordRequest(method, route string, status int, elapsed time.Duration) {
	key := method + "|" + route
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	if s.routeMetrics == nil {
		s.routeMetrics = make(map[string]*requestMetric)
	}
	m := s.routeMetrics[key]
	if m == nil {
		m = &requestMetric{statuses: make(map[int]uint64)}
		s.routeMetrics[key] = m
	}
	m.count++
	if elapsed > 0 {
		m.durationNanos += uint64(elapsed)
	}
	for i, bound := range requestDurationBounds {
		if elapsed <= bound {
			m.buckets[i]++
		}
	}
	m.statuses[status]++
}

func (s *service) metricsText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP testagram_http_requests_total Total HTTP requests handled by this process.\n# TYPE testagram_http_requests_total counter\ntestagram_http_requests_total %d\n", s.requests.Load())
	fmt.Fprintf(&b, "# HELP testagram_rate_limited_requests_total Requests denied by the shared rate limiter.\n# TYPE testagram_rate_limited_requests_total counter\ntestagram_rate_limited_requests_total %d\n", s.rateLimited.Load())
	fmt.Fprintf(&b, "# HELP testagram_capability_rate_limit_errors_total PostgreSQL rate-limit check failures.\n# TYPE testagram_capability_rate_limit_errors_total counter\ntestagram_capability_rate_limit_errors_total %d\n", s.capabilityRateLimitErrors.Load())
	fmt.Fprintf(&b, "# HELP testagram_algorithm_requests_total Requests sent to the private feed ranker.\n# TYPE testagram_algorithm_requests_total counter\ntestagram_algorithm_requests_total %d\n", s.algorithmRequests.Load())
	fmt.Fprintf(&b, "# HELP testagram_algorithm_failures_total Ranker failures that triggered chronological fallback.\n# TYPE testagram_algorithm_failures_total counter\ntestagram_algorithm_failures_total %d\n", s.algorithmFailures.Load())

	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	fmt.Fprintln(&b, "# HELP testagram_http_requests_by_route_total Requests by normalized route, method, and status.")
	fmt.Fprintln(&b, "# TYPE testagram_http_requests_by_route_total counter")
	fmt.Fprintln(&b, "# HELP testagram_http_request_duration_seconds HTTP request duration histogram by normalized route and method.")
	fmt.Fprintln(&b, "# TYPE testagram_http_request_duration_seconds histogram")

	keys := make([]string, 0, len(s.routeMetrics))
	for key := range s.routeMetrics {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		parts := strings.SplitN(key, "|", 2)
		method, route := parts[0], parts[1]
		m := s.routeMetrics[key]
		for _, status := range sortedStatusCodes(m.statuses) {
			fmt.Fprintf(&b, "testagram_http_requests_by_route_total{method=%q,route=%q,status=%q} %d\n",
				method, route, strconv.Itoa(status), m.statuses[status])
		}
		for i, bound := range requestDurationBounds {
			fmt.Fprintf(&b, "testagram_http_request_duration_seconds_bucket{method=%q,route=%q,le=%q} %d\n",
				method, route, strconv.FormatFloat(bound.Seconds(), 'f', -1, 64), m.buckets[i])
		}
		fmt.Fprintf(&b, "testagram_http_request_duration_seconds_bucket{method=%q,route=%q,le=%q} %d\n",
			method, route, "+Inf", m.count)
		fmt.Fprintf(&b, "testagram_http_request_duration_seconds_sum{method=%q,route=%q} %.9f\n",
			method, route, float64(m.durationNanos)/float64(time.Second))
		fmt.Fprintf(&b, "testagram_http_request_duration_seconds_count{method=%q,route=%q} %d\n",
			method, route, m.count)
	}

	capabilityGroups := make([]string, 0, len(s.capabilityMetrics))
	for group := range s.capabilityMetrics {
		capabilityGroups = append(capabilityGroups, group)
	}
	sort.Strings(capabilityGroups)
	fmt.Fprintln(&b, "# HELP testagram_capability_requests_total Capability gateway requests by bounded capability group and response status.")
	fmt.Fprintln(&b, "# TYPE testagram_capability_requests_total counter")
	fmt.Fprintln(&b, "# HELP testagram_capability_request_duration_seconds Capability gateway request duration histogram by bounded capability group.")
	fmt.Fprintln(&b, "# TYPE testagram_capability_request_duration_seconds histogram")
	for _, group := range capabilityGroups {
		m := s.capabilityMetrics[group]
		for _, status := range sortedStatusCodes(m.statuses) {
			fmt.Fprintf(&b, "testagram_capability_requests_total{group=%q,status=%q} %d\n", group, strconv.Itoa(status), m.statuses[status])
		}
		for i, bound := range requestDurationBounds {
			fmt.Fprintf(&b, "testagram_capability_request_duration_seconds_bucket{group=%q,le=%q} %d\n", group, strconv.FormatFloat(bound.Seconds(), 'f', -1, 64), m.buckets[i])
		}
		fmt.Fprintf(&b, "testagram_capability_request_duration_seconds_bucket{group=%q,le=%q} %d\n", group, "+Inf", m.count)
		fmt.Fprintf(&b, "testagram_capability_request_duration_seconds_sum{group=%q} %.9f\n", group, float64(m.durationNanos)/float64(time.Second))
		fmt.Fprintf(&b, "testagram_capability_request_duration_seconds_count{group=%q} %d\n", group, m.count)
	}

	if s.db != nil {
		stats := s.db.Stat()
		fmt.Fprintf(&b, "# HELP testagram_db_pool_total_connections Total PostgreSQL pool connections.\n# TYPE testagram_db_pool_total_connections gauge\ntestagram_db_pool_total_connections %d\n", stats.TotalConns())
		fmt.Fprintf(&b, "# HELP testagram_db_pool_idle_connections Idle PostgreSQL pool connections.\n# TYPE testagram_db_pool_idle_connections gauge\ntestagram_db_pool_idle_connections %d\n", stats.IdleConns())
		fmt.Fprintf(&b, "# HELP testagram_db_pool_acquired_connections Acquired PostgreSQL pool connections.\n# TYPE testagram_db_pool_acquired_connections gauge\ntestagram_db_pool_acquired_connections %d\n", stats.AcquiredConns())
		fmt.Fprintf(&b, "# HELP testagram_db_pool_max_connections Configured maximum PostgreSQL pool connections.\n# TYPE testagram_db_pool_max_connections gauge\ntestagram_db_pool_max_connections %d\n", stats.MaxConns())
	}
	upstreamGroups := make([]string, 0, len(s.upstreamMetrics))
	for group := range s.upstreamMetrics {
		upstreamGroups = append(upstreamGroups, group)
	}
	sort.Strings(upstreamGroups)
	fmt.Fprintln(&b, "# HELP testagram_upstream_requests_total Requests to the canonical upstream, by bounded capability group and outcome.")
	fmt.Fprintln(&b, "# TYPE testagram_upstream_requests_total counter")
	fmt.Fprintln(&b, "# HELP testagram_upstream_response_status_total HTTP response statuses returned by the canonical upstream.")
	fmt.Fprintln(&b, "# TYPE testagram_upstream_response_status_total counter")
	fmt.Fprintln(&b, "# HELP testagram_upstream_request_duration_seconds Duration of canonical upstream requests by bounded capability group.")
	fmt.Fprintln(&b, "# TYPE testagram_upstream_request_duration_seconds histogram")
	for _, group := range upstreamGroups {
		m := s.upstreamMetrics[group]
		outcomes := make([]string, 0, len(m.outcomes))
		for outcome := range m.outcomes {
			outcomes = append(outcomes, outcome)
		}
		sort.Strings(outcomes)
		for _, outcome := range outcomes {
			fmt.Fprintf(&b, "testagram_upstream_requests_total{group=%q,outcome=%q} %d\n", group, outcome, m.outcomes[outcome])
		}
		for _, status := range sortedStatusCodes(m.statuses) {
			fmt.Fprintf(&b, "testagram_upstream_response_status_total{group=%q,status=%q} %d\n", group, strconv.Itoa(status), m.statuses[status])
		}
		for i, bound := range requestDurationBounds {
			fmt.Fprintf(&b, "testagram_upstream_request_duration_seconds_bucket{group=%q,le=%q} %d\n", group, strconv.FormatFloat(bound.Seconds(), 'f', -1, 64), m.buckets[i])
		}
		fmt.Fprintf(&b, "testagram_upstream_request_duration_seconds_bucket{group=%q,le=%q} %d\n", group, "+Inf", m.count)
		fmt.Fprintf(&b, "testagram_upstream_request_duration_seconds_sum{group=%q} %.9f\n", group, float64(m.durationNanos)/float64(time.Second))
		fmt.Fprintf(&b, "testagram_upstream_request_duration_seconds_count{group=%q} %d\n", group, m.count)
	}
	return b.String()
}

func sortedStatusCodes(statuses map[int]uint64) []int {
	codes := make([]int, 0, len(statuses))
	for code := range statuses {
		codes = append(codes, code)
	}
	sort.Ints(codes)
	return codes
}

func (s *service) routes() http.Handler {
	mux := http.NewServeMux()
	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		// Public liveness is independent of PostgreSQL readiness. Keep both
		// paths identical; /health is the canonical externally probed route.
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Testagram-Service", "testagram-api")
		w.Header().Set("X-Testagram-Health-Contract", "v1")
		revision := normalizedBuildRevision()
		w.Header().Set("X-Testagram-Revision", revision)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "{\"ok\":true,\"service\":\"testagram-api\",\"revision\":%q}\n", revision)
	}
	mux.HandleFunc("GET /health", healthHandler)
	mux.HandleFunc("GET /healthz", healthHandler)
	mux.HandleFunc("GET /internal/edge/recovery-ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.edgeRecoveryReadinessToken == "" || provided == "" ||
			subtle.ConstantTimeCompare([]byte(provided), []byte(s.edgeRecoveryReadinessToken)) != 1 {
			// Do not disclose this edge-only capability to unauthenticated callers.
			http.NotFound(w, r)
			return
		}
		// PostgreSQL reachability alone is insufficient for a successful
		// native sign-in. Do not announce application readiness while the
		// signing capability required by the login/session routes is absent.
		if len(strings.TrimSpace(os.Getenv("TESTAGRAM_AUTH_JWT_SECRET"))) < 32 {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		if s.db == nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.db.Ping(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		// A live PostgreSQL socket is not enough: the authentication and
		// protected-profile queries must be able to resolve their required
		// migrated relations before the edge tells a waiting login to retry.
		if err := nativeAuthReadinessSchema(ctx, s.db); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"ready":true,"service":"testagram-api"}`))
	})

	// Testagram-owned identity enrollment and private evidence intake.
	mux.HandleFunc("OPTIONS /api/identity/applications", s.mediaPreflight)
	mux.HandleFunc("OPTIONS /api/identity/applications/{application_id}", s.mediaPreflight)
	mux.HandleFunc("OPTIONS /api/identity/applications/{application_id}/provisioning-token", s.mediaPreflight)
	mux.HandleFunc("POST /api/identity/applications/{application_id}/provisioning-token", s.identityProvisioningToken)
	mux.HandleFunc("OPTIONS /api/identity/applications/{application_id}/redeem", s.mediaPreflight)
	mux.HandleFunc("POST /api/identity/applications/{application_id}/redeem", s.identityProvisioningRedeemNative)
	mux.HandleFunc("OPTIONS /api/identity/applications/{application_id}/verify-email", s.mediaPreflight)
	mux.HandleFunc("POST /api/identity/applications/{application_id}/verify-email", s.identityProvisioningVerifyEmail)
	mux.HandleFunc("OPTIONS /api/identity/applications/{application_id}/resend-verification", s.mediaPreflight)
	mux.HandleFunc("POST /api/identity/applications/{application_id}/resend-verification", s.identityProvisioningResendVerification)
	mux.HandleFunc("POST /api/identity/applications", s.identityApplicationCreate)
	mux.HandleFunc("GET /api/identity/applications/{application_id}", s.identityApplicationStatus)
	mux.HandleFunc("OPTIONS /api/identity/sessions/{session_id}", s.mediaPreflight)
	mux.HandleFunc("GET /api/identity/sessions/{session_id}", s.identitySessionStatus)
	if s.identityEvidenceStorageConfigured() {
		// Evidence endpoints do not exist on the public API when the dedicated
		// Data Centre identity-evidence capability is disabled. This is a route
		// boundary, not merely a handler-level 503 response.
		mux.HandleFunc("OPTIONS /api/identity/sessions/{session_id}/evidence/upload-url", s.mediaPreflight)
		mux.HandleFunc("POST /api/identity/sessions/{session_id}/evidence/upload-url", s.identityEvidenceUploadURL)
		mux.HandleFunc("OPTIONS /api/identity/sessions/{session_id}/evidence/{evidence_id}/upload", s.mediaPreflight)
		mux.HandleFunc("PUT /api/identity/sessions/{session_id}/evidence/{evidence_id}/upload", s.identityEvidenceUpload)
		mux.HandleFunc("OPTIONS /api/identity/sessions/{session_id}/evidence/submit", s.mediaPreflight)
		mux.HandleFunc("POST /api/identity/sessions/{session_id}/evidence/submit", s.identityEvidenceSubmit)
		mux.HandleFunc("OPTIONS /api/admin/identity/sessions/{session_id}/evidence/{evidence_id}", s.mediaPreflight)
		mux.HandleFunc("GET /api/admin/identity/sessions/{session_id}/evidence/{evidence_id}", s.identityReviewEvidence)
	}
	mux.HandleFunc("OPTIONS /api/admin/identity/review-queue", s.mediaPreflight)
	mux.HandleFunc("GET /api/admin/identity/review-queue", s.identityReviewQueue)
	mux.HandleFunc("OPTIONS /api/admin/identity/sessions/{session_id}/decision", s.mediaPreflight)
	mux.HandleFunc("POST /api/admin/identity/sessions/{session_id}/decision", s.identityReviewDecision)
	mux.HandleFunc("OPTIONS /api/admin/moderation/{path...}", s.mediaPreflight)
	mux.HandleFunc("GET /api/admin/moderation/reports", s.socialModerationQueue)
	mux.HandleFunc("POST /api/admin/moderation/reports/{report_id}/triage", s.socialModerationTriage)
	mux.HandleFunc("GET /api/admin/moderation/prepublication", s.socialPrepublicationQueue)
	mux.HandleFunc("POST /api/admin/moderation/prepublication/{review_id}/decision", s.socialPrepublicationDecision)
	mux.HandleFunc("POST /api/admin/moderation/reports/{report_id}/action", s.socialModerationApply)
	mux.HandleFunc("GET /api/admin/moderation/appeals", s.socialModerationAppealsQueue)
	mux.HandleFunc("POST /api/admin/moderation/appeals/{appeal_id}/decision", s.socialModerationAppealDecide)
	// Independent authentication routes use Testagram-owned PostgreSQL; external caches are not part of this request path.
	for _, action := range []string{"signup", "resend-verification", "verify-email", "login", "refresh", "logout", "logout-all", "forgot-password", "reset-password"} {
		action := action
		mux.HandleFunc("OPTIONS /api/auth/"+action, func(w http.ResponseWriter, r *http.Request) { s.authRespond(w, r, action) })
		mux.HandleFunc("POST /api/auth/"+action, func(w http.ResponseWriter, r *http.Request) { s.authRespond(w, r, action) })
	}
	mux.HandleFunc("OPTIONS /api/me/profile", s.mediaPreflight)
	mux.HandleFunc("GET /api/me/profile", s.socialMyProfileRead)
	mux.HandleFunc("PUT /api/me/profile", s.socialMyProfileUpdate)
	mux.HandleFunc("OPTIONS /api/me/federation", s.mediaPreflight)
	mux.HandleFunc("GET /api/me/federation", s.federationPreference)
	mux.HandleFunc("PUT /api/me/federation", s.federationPreference)
	mux.HandleFunc("OPTIONS /api/me/email-notifications", s.mediaPreflight)
	mux.HandleFunc("GET /api/me/email-notifications", s.socialEmailPreferences)
	mux.HandleFunc("PUT /api/me/email-notifications", s.socialEmailPreferences)
	mux.HandleFunc("OPTIONS /api/me/notification-preferences", s.mediaPreflight)
	mux.HandleFunc("GET /api/me/notification-preferences", s.notificationPreferences)
	mux.HandleFunc("PUT /api/me/notification-preferences", s.notificationPreferences)
	mux.HandleFunc("OPTIONS /api/me/push-devices", s.mediaPreflight)
	mux.HandleFunc("GET /api/me/push-devices", s.pushDevices)
	mux.HandleFunc("POST /api/me/push-devices", s.pushDevices)
	mux.HandleFunc("OPTIONS /api/me/push-devices/{device_id}", s.mediaPreflight)
	mux.HandleFunc("DELETE /api/me/push-devices/{device_id}", s.pushDevices)
	mux.HandleFunc("OPTIONS /api/federation/subscriptions", s.mediaPreflight)
	mux.HandleFunc("GET /api/federation/subscriptions", s.remoteAuthorSubscriptions)
	mux.HandleFunc("POST /api/federation/subscriptions", s.remoteAuthorSubscriptions)
	mux.HandleFunc("OPTIONS /api/federation/subscriptions/{subscription_id}", s.mediaPreflight)
	mux.HandleFunc("DELETE /api/federation/subscriptions/{subscription_id}", s.removeRemoteAuthorSubscription)
	mux.HandleFunc("OPTIONS /api/feed/home", s.mediaPreflight)
	mux.HandleFunc("GET /api/feed/home", s.homeFeed)
	mux.HandleFunc("OPTIONS /api/feed/public", s.mediaPreflight)
	mux.HandleFunc("GET /api/feed/public", s.publicHomeFeed)
	mux.HandleFunc("OPTIONS /v1/feed/home", s.mediaPreflight)
	mux.HandleFunc("GET /v1/feed/home", s.homeFeed)
	mux.HandleFunc("OPTIONS /v1/feed/public", s.mediaPreflight)
	mux.HandleFunc("GET /v1/feed/public", s.publicHomeFeed)
	mux.HandleFunc("GET /api/hashtags/trending", s.socialTrendingHashtags)
	mux.HandleFunc("GET /api/trends/words", s.socialTrendingWords)
	mux.HandleFunc("GET /api/hashtags/{tag}", s.socialHashtagRead)
	mux.HandleFunc("GET /api/hashtags/{tag}/follow", s.socialHashtagFollowState)
	mux.HandleFunc("POST /api/hashtags/{tag}/follow", s.socialHashtagFollow)
	mux.HandleFunc("DELETE /api/hashtags/{tag}/follow", s.socialHashtagUnfollow)
	mux.HandleFunc("GET /api/search", s.advancedSearchAPI)
	mux.HandleFunc("OPTIONS /api/knowledge/{path...}", s.mediaPreflight)
	mux.HandleFunc("GET /api/knowledge/topics", s.knowledgeTopics)
	mux.HandleFunc("GET /api/knowledge/topics/{topic_slug}", s.knowledgeTopicRead)
	mux.HandleFunc("POST /api/knowledge/topics/{topic_slug}/follow", s.knowledgeTopicFollow)
	mux.HandleFunc("DELETE /api/knowledge/topics/{topic_slug}/follow", s.knowledgeTopicFollow)
	mux.HandleFunc("GET /api/knowledge/topics/{topic_slug}/questions", s.knowledgeQuestions)
	mux.HandleFunc("GET /api/knowledge/questions", s.knowledgeQuestions)
	mux.HandleFunc("POST /api/knowledge/questions", s.knowledgeQuestions)
	mux.HandleFunc("GET /api/knowledge/questions/{question_id}", s.knowledgeQuestionRead)
	mux.HandleFunc("POST /api/knowledge/questions/{question_id}/answers", s.knowledgeAnswerCreate)
	mux.HandleFunc("POST /api/knowledge/questions/{question_id}/answers/{answer_id}/accept", s.knowledgeAnswerAccept)
	mux.HandleFunc("OPTIONS /api/social/{path...}", s.mediaPreflight)
	mux.HandleFunc("GET /api/social/profiles/{user_id}", s.socialProfileRead)
	mux.HandleFunc("GET /api/social/profiles/{user_id}/avatar", s.profileAvatarRead)
	mux.HandleFunc("GET /api/social/profiles/{user_id}/connections", s.socialProfileConnections)
	mux.HandleFunc("GET /api/social/profiles/{user_id}/posts", s.socialProfilePosts)
	mux.HandleFunc("GET /api/social/follows/{target_user_id}", s.socialFollowState)
	mux.HandleFunc("POST /api/social/follows", s.socialFollow)
	mux.HandleFunc("GET /api/social/follow-requests", s.socialFollowRequests)
	mux.HandleFunc("POST /api/social/follow-requests/{follower_id}/accept", s.socialAcceptFollowRequest)
	mux.HandleFunc("POST /api/social/follow-requests/{follower_id}/reject", s.socialRejectFollowRequest)
	mux.HandleFunc("DELETE /api/social/follows/{target_user_id}", s.socialUnfollow)
	mux.HandleFunc("POST /api/social/blocks", s.socialBlock)
	mux.HandleFunc("DELETE /api/social/blocks/{target_user_id}", s.socialUnblock)
	mux.HandleFunc("POST /api/social/posts", s.socialPostCreate)
	mux.HandleFunc("GET /api/social/drafts", s.socialDraftsList)
	mux.HandleFunc("POST /api/social/drafts", s.socialDraftCreate)
	mux.HandleFunc("GET /api/social/drafts/{draft_id}", s.socialDraftRead)
	mux.HandleFunc("PUT /api/social/drafts/{draft_id}", s.socialDraftUpdate)
	mux.HandleFunc("DELETE /api/social/drafts/{draft_id}", s.socialDraftDelete)
	mux.HandleFunc("GET /api/social/stories", s.socialStoriesList)
	mux.HandleFunc("POST /api/social/stories", s.socialStoryCreate)
	mux.HandleFunc("GET /api/social/stories/{story_id}", s.socialStoryRead)
	mux.HandleFunc("DELETE /api/social/stories/{story_id}", s.socialStoryDelete)
	mux.HandleFunc("POST /api/social/stories/{story_id}/views", s.socialStoryView)
	mux.HandleFunc("PUT /api/social/stories/{story_id}/reaction", s.socialStoryReact)
	mux.HandleFunc("DELETE /api/social/stories/{story_id}/reaction", s.socialStoryUnreact)
	mux.HandleFunc("POST /api/social/reports", s.socialReportCreate)
	mux.HandleFunc("GET /api/social/reports/{report_id}", s.socialReportStatus)
	mux.HandleFunc("POST /api/social/moderation/appeals", s.socialAppealCreate)
	mux.HandleFunc("GET /api/social/moderation/reviews/{review_id}", s.socialPrepublicationReviewStatus)
	mux.HandleFunc("GET /api/social/moderation/appeals/{appeal_id}", s.socialAppealStatus)
	mux.HandleFunc("GET /api/social/posts/{post_id}", s.socialPostRead)
	mux.HandleFunc("GET /api/social/bookmarks", s.socialBookmarksFeed)
	mux.HandleFunc("POST /api/social/posts/{post_id}/view", s.socialPostView)
	mux.HandleFunc("GET /api/threads", s.threadsList)
	mux.HandleFunc("GET /api/threads/{thread_id}", s.threadRead)
	mux.HandleFunc("POST /api/threads", s.threadCreate)
	mux.HandleFunc("POST /api/threads/{thread_id}/media", s.threadAttachMedia)
	mux.HandleFunc("DELETE /api/threads/{thread_id}", s.threadDelete)
	mux.HandleFunc("POST /api/threads/reposts/states", s.threadRepostStates)
	mux.HandleFunc("POST /api/threads/bookmarks/states", s.threadBookmarkStates)
	mux.HandleFunc("POST /api/threads/{thread_id}/bookmarks/toggle", s.threadBookmarkToggle)
	mux.HandleFunc("GET /api/threads/{thread_id}/likes", s.threadLikesList)
	mux.HandleFunc("GET /api/threads/{thread_id}/likes/state", s.threadLikeState)
	mux.HandleFunc("POST /api/threads/likes/states", s.threadLikeStates)
	mux.HandleFunc("POST /api/threads/{thread_id}/likes/toggle", s.threadLikeToggle)
	mux.HandleFunc("GET /api/threads/{thread_id}/reposts", s.threadRepostsList)
	mux.HandleFunc("GET /api/threads/{thread_id}/reposts/state", s.threadRepostState)
	mux.HandleFunc("POST /api/threads/{thread_id}/reposts/toggle", s.threadRepostToggle)
	mux.HandleFunc("GET /api/social/lists", s.socialListsList)
	mux.HandleFunc("POST /api/social/lists", s.socialListCreate)
	mux.HandleFunc("GET /api/social/lists/{list_id}", s.socialListRead)
	mux.HandleFunc("DELETE /api/social/lists/{list_id}", s.socialListDelete)
	mux.HandleFunc("GET /api/social/lists/{list_id}/members", s.socialListMembers)
	mux.HandleFunc("POST /api/social/lists/{list_id}/members", s.socialListMemberAdd)
	mux.HandleFunc("DELETE /api/social/lists/{list_id}/members/{member_id}", s.socialListMemberRemove)
	mux.HandleFunc("GET /api/social/history", s.browsingHistoryList)
	mux.HandleFunc("POST /api/social/history", s.browsingHistoryRecord)
	mux.HandleFunc("POST /api/iptv/social", s.iptvSocial)
	mux.HandleFunc("DELETE /api/social/history", s.browsingHistoryClear)
	mux.HandleFunc("GET /api/social/polls", s.pollsList)
	mux.HandleFunc("POST /api/social/polls", s.pollCreate)
	mux.HandleFunc("GET /api/social/polls/{poll_id}", s.pollRead)
	mux.HandleFunc("POST /api/social/polls/{poll_id}/vote", s.pollVote)
	mux.HandleFunc("GET /api/social/posts/{post_id}/poll", s.pollByPostRead)
	mux.HandleFunc("GET /api/social/posts/{post_id}/interaction-summary", s.socialInteractionSummary)
	mux.HandleFunc("GET /api/social/posts/{post_id}/interactions/{kind}", s.socialPostInteractionsList)
	mux.HandleFunc("GET /api/social/posts/{post_id}/reaction", s.socialReactionState)
	mux.HandleFunc("POST /api/social/posts/{post_id}/reaction", s.socialReact)
	mux.HandleFunc("DELETE /api/social/posts/{post_id}/reaction", s.socialUnreact)
	mux.HandleFunc("GET /api/social/posts/{post_id}/reposts", s.socialRepostState)
	mux.HandleFunc("GET /api/social/posts/{post_id}/replies", s.socialPostRepliesList)
	mux.HandleFunc("POST /api/social/posts/{post_id}/replies", s.socialReply)
	mux.HandleFunc("POST /api/social/posts/{post_id}/reposts", s.socialRepost)
	mux.HandleFunc("DELETE /api/social/posts/{post_id}/reposts", s.socialUnrepost)
	mux.HandleFunc("POST /api/social/posts/{post_id}/bookmarks", s.socialBookmark)
	mux.HandleFunc("DELETE /api/social/posts/{post_id}/bookmarks", s.socialUnbookmark)
	mux.HandleFunc("PUT /api/social/lists/{list_id}/pin", s.socialListPinUpdate)
	mux.HandleFunc("GET /api/social/suggestions", s.socialAccountSuggestions)
	mux.HandleFunc("OPTIONS /api/social/suggestions", s.mediaPreflight)
	mux.HandleFunc("GET /api/social/notifications", s.socialNotifications)
	mux.HandleFunc("OPTIONS /api/social/notifications/stream", s.mediaPreflight)
	mux.HandleFunc("GET /api/social/notifications/stream", s.socialNotificationStream)
	mux.HandleFunc("POST /api/social/notifications/{notification_id}/read", s.socialMarkNotificationRead)
	mux.HandleFunc("GET /api/email/unsubscribe", s.socialEmailUnsubscribe)
	mux.HandleFunc("POST /api/email/unsubscribe", s.socialEmailUnsubscribe)
	// Cloudflare is an inbound-only bounce transport; Testagram authenticates and processes the original MIME payload.
	mux.HandleFunc("POST "+nativeBounceIngressPath, s.nativeBounceHTTP)
	mux.HandleFunc("OPTIONS /api/capability", s.capability)
	mux.HandleFunc("POST /api/capability", s.capability)
	mux.HandleFunc("POST /api/wallet/mpesa/callback", s.mpesaCallback)
	// Creator video traffic enters through the canonical Backend API; the
	// private Data Centre service is never a Flutter-facing origin.

	mux.HandleFunc("GET /api/video/feed", s.videoFeed)
	mux.HandleFunc("OPTIONS /api/video/feed", s.mediaPreflight)
	mux.HandleFunc("POST /api/video/uploads/{video_id}/view", s.videoView)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}/view", s.mediaPreflight)
	mux.HandleFunc("POST /api/video/uploads/{video_id}/like", s.videoLike)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}/like", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/uploads/{video_id}/comments", s.videoComments)
	mux.HandleFunc("POST /api/video/uploads/{video_id}/comments", s.videoComments)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}/comments", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/uploads/{video_id}/manifest", s.videoManifest)
	mux.HandleFunc("GET /api/video/uploads/{video_id}/poster", s.videoPoster)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}/manifest", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/uploads/{video_id}/hls/{file}", s.videoHLS)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}/hls/{file}", s.mediaPreflight)

	mux.HandleFunc("OPTIONS /api/video/channels", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/channels", s.videoChannels)
	mux.HandleFunc("OPTIONS /api/video/channels/{channel_id}", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/channels/{channel_id}", s.videoPublicChannel)
	mux.HandleFunc("POST /api/video/channels", s.videoChannels)
	mux.HandleFunc("OPTIONS /api/video/subscriptions", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/subscriptions", s.videoSubscriptions)
	mux.HandleFunc("OPTIONS /api/video/channels/{channel_id}/subscribe", s.mediaPreflight)
	mux.HandleFunc("POST /api/video/channels/{channel_id}/subscribe", s.videoChannelSubscribe)
	mux.HandleFunc("DELETE /api/video/channels/{channel_id}/subscribe", s.videoChannelSubscribe)
	mux.HandleFunc("OPTIONS /api/video/uploads", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/uploads", s.videoOwnedList)
	mux.HandleFunc("POST /api/video/uploads", s.videoUpload)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}", s.mediaPreflight)
	mux.HandleFunc("GET /api/video/uploads/{video_id}", s.videoStatus)
	mux.HandleFunc("DELETE /api/video/uploads/{video_id}", s.videoDelete)
	mux.HandleFunc("OPTIONS /api/video/uploads/{video_id}/publish", s.mediaPreflight)
	mux.HandleFunc("POST /api/video/uploads/{video_id}/publish", s.videoPublish)
	mux.HandleFunc("OPTIONS /api/media/upload-intent", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/upload-intent", s.mediaUploadIntent)
	// Browser uploads use cross-origin PUT with Authorization and Content-Type,
	// so the bounded upload gateway must explicitly handle the OPTIONS preflight.
	mux.HandleFunc("OPTIONS /api/media/upload", s.mediaPreflight)
	mux.HandleFunc("PUT /api/media/upload", s.mediaUploadGateway)
	mux.HandleFunc("OPTIONS /api/media/complete", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/complete", s.mediaComplete)
	mux.HandleFunc("OPTIONS /api/media/delete", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/delete", s.mediaDelete)
	mux.HandleFunc("OPTIONS /api/media/attach", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/attach", s.mediaAttach)
	if s.freshMediaInternalToken != "" {
		mux.HandleFunc("POST /internal/media/fresh/register", s.registerFreshMediaAsset)
		mux.HandleFunc("POST /internal/media/fresh/revoke", s.revokeFreshMediaAsset)
		mux.HandleFunc("POST /internal/media/fresh/cdn-download-url", s.freshMediaCDNDownloadURL)
	}
	mux.HandleFunc("GET /internal/tv/catalog", s.tvCatalogRead)
	mux.HandleFunc("POST /internal/tv/health", s.tvHealthBatch)
	mux.HandleFunc("GET /api/tv/health", s.tvHealthRead)
	mux.HandleFunc("GET /api/replication/public/{origin}/{entity_type}/{entity_id}", s.publicReplicationProjection)
	if s.replicationReceiver != nil {
		mux.Handle("POST /internal/replication/events", s.replicationReceiver)
	}
	mux.HandleFunc("GET /internal/cdn/v1/{key...}", s.mediaCDNOrigin)
	mux.HandleFunc("HEAD /internal/cdn/v1/{key...}", s.mediaCDNOrigin)
	mux.HandleFunc("OPTIONS /api/media/cdn-download-url", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/cdn-download-url", s.mediaCDNDownloadURL)
	mux.HandleFunc("OPTIONS /api/media/private-download-url", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/private-download-url", s.mediaPrivateDownloadURL)
	mux.HandleFunc("OPTIONS /api/media/list", s.mediaPreflight)
	mux.HandleFunc("POST /api/media/list", s.mediaList)
	return s.instrument(mux)
}

func (s *service) internalRoutes() http.Handler {
	mux := http.NewServeMux()
	// Media takedowns are operator-only and must never be reachable through
	// the public API listener, even when the shared moderation token is set.
	mux.HandleFunc("POST /internal/media/quarantine", s.mediaQuarantine)
	if s.videoMediaInternalToken != "" {
		mux.HandleFunc("GET /internal/video/media-assets/readyz", s.videoMediaAssetReady)
		mux.HandleFunc("POST /internal/video/media-assets", s.videoMediaAssetRegister)
		mux.HandleFunc("POST /internal/video/media-assets/revoke", s.videoMediaAssetRevoke)
		mux.HandleFunc("POST /internal/video/media-assets/visibility", s.videoMediaAssetVisibility)
	}
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if s.db == nil {
			http.Error(w, "database not configured", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.db.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		ready, err := socialSearchSchemaReady(ctx, s.db)
		if err != nil {
			log.Printf("event=readiness_failed component=social_search error_type=%T", err)
			http.Error(w, "social search schema unavailable", http.StatusServiceUnavailable)
			return
		}
		if !ready {
			http.Error(w, "social search schema unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		var output strings.Builder
		output.WriteString(s.metricsText())
		if s.db != nil {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			var outboxPending, oldestOutboxSeconds, outboxFailed, inboxPending, oldestInboxSeconds, inboxRejected, inboxStale, inboxRejected24h int64
			err := s.db.QueryRow(ctx, `
				SELECT count(*) FILTER (WHERE delivered_at IS NULL AND failed_at IS NULL),
				       COALESCE(EXTRACT(EPOCH FROM (now() - min(created_at) FILTER (WHERE delivered_at IS NULL AND failed_at IS NULL)))::bigint, 0),
				       count(*) FILTER (WHERE failed_at IS NOT NULL)
				FROM platform_replication_outbox`).Scan(&outboxPending, &oldestOutboxSeconds, &outboxFailed)
			if err == nil {
				err = s.db.QueryRow(ctx, `
					SELECT count(*) FILTER (WHERE applied_at IS NULL AND outcome IN ('received','retry')),
					       COALESCE(EXTRACT(EPOCH FROM (now() - min(received_at) FILTER (WHERE applied_at IS NULL AND outcome IN ('received','retry'))))::bigint, 0),
					       count(*) FILTER (WHERE outcome = 'rejected'),
					       count(*) FILTER (WHERE outcome = 'stale'),
					       count(*) FILTER (WHERE outcome = 'rejected' AND received_at >= now() - interval '24 hours')
					FROM platform_replication_inbox`).Scan(&inboxPending, &oldestInboxSeconds, &inboxRejected, &inboxStale, &inboxRejected24h)
			}
			if err == nil {
				fmt.Fprintf(&output, "testagram_replication_outbox_pending %d\n", outboxPending)
				fmt.Fprintf(&output, "testagram_replication_outbox_oldest_seconds %d\n", oldestOutboxSeconds)
				fmt.Fprintf(&output, "testagram_replication_outbox_failed_total %d\n", outboxFailed)
				fmt.Fprintf(&output, "testagram_replication_inbox_pending %d\n", inboxPending)
				fmt.Fprintf(&output, "testagram_replication_inbox_oldest_seconds %d\n", oldestInboxSeconds)
				fmt.Fprintf(&output, "testagram_replication_inbox_rejected_total %d\n", inboxRejected)
				fmt.Fprintf(&output, "testagram_replication_inbox_rejected_24h %d\n", inboxRejected24h)
				fmt.Fprintf(&output, "testagram_replication_inbox_stale_total %d\n", inboxStale)
			}
		}
		if s.db != nil {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			var mailPending, mailOldestPendingSeconds, mailSending, mailSent, mailDead, mailUncertain int64
			var mailDelivered, mailDeferred, mailBounced, mailFailed, mailComplained, mailEventsPending int64
			mailErr := s.db.QueryRow(ctx, `
				SELECT count(*) FILTER (WHERE status='pending'),
				       COALESCE(EXTRACT(EPOCH FROM (now() - min(created_at) FILTER (WHERE status='pending')))::bigint,0),
				       count(*) FILTER (WHERE status='sending'),
				       count(*) FILTER (WHERE status='sent'),
				       count(*) FILTER (WHERE status='dead'),
				       count(*) FILTER (WHERE status='uncertain'),
				       count(*) FILTER (WHERE delivery_status='delivered'),
				       count(*) FILTER (WHERE delivery_status='deferred'),
				       count(*) FILTER (WHERE delivery_status='bounced'),
				       count(*) FILTER (WHERE delivery_status='failed'),
				       count(*) FILTER (WHERE delivery_status='complained')
				FROM testagram_mail.outbox
			`).Scan(&mailPending, &mailOldestPendingSeconds, &mailSending, &mailSent, &mailDead, &mailUncertain,
				&mailDelivered, &mailDeferred, &mailBounced, &mailFailed, &mailComplained)
			if mailErr == nil {
				mailErr = s.db.QueryRow(ctx, "SELECT count(*) FROM testagram_mail.delivery_events WHERE processed_at IS NULL").Scan(&mailEventsPending)
			}
			if mailErr == nil {
				output.WriteString("testagram_mail_outbox_metrics_available 1\n")
				fmt.Fprintf(&output, "testagram_mail_outbox_pending %d\n", mailPending)
				fmt.Fprintf(&output, "testagram_mail_outbox_oldest_pending_seconds %d\n", mailOldestPendingSeconds)
				fmt.Fprintf(&output, "testagram_mail_outbox_sending %d\n", mailSending)
				fmt.Fprintf(&output, "testagram_mail_outbox_sent_total %d\n", mailSent)
				fmt.Fprintf(&output, "testagram_mail_outbox_dead_total %d\n", mailDead)
				fmt.Fprintf(&output, "testagram_mail_outbox_uncertain_total %d\n", mailUncertain)
				fmt.Fprintf(&output, "testagram_mail_delivery_delivered_total %d\n", mailDelivered)
				fmt.Fprintf(&output, "testagram_mail_delivery_deferred_total %d\n", mailDeferred)
				fmt.Fprintf(&output, "testagram_mail_delivery_bounced_total %d\n", mailBounced)
				fmt.Fprintf(&output, "testagram_mail_delivery_failed_total %d\n", mailFailed)
				fmt.Fprintf(&output, "testagram_mail_delivery_complained_total %d\n", mailComplained)
				fmt.Fprintf(&output, "testagram_mail_delivery_events_pending %d\n", mailEventsPending)
			} else {
				output.WriteString("testagram_mail_outbox_metrics_available 0\n")
			}
			mailProviderReady := 0
			if mailRuntimeConfigurationError() == nil {
				mailProviderReady = 1
			}
			fmt.Fprintf(&output, "testagram_mail_provider_configured %d\n", mailProviderReady)
		}
		_, _ = w.Write([]byte(output.String()))
	})
	mux.HandleFunc("GET /internal/v1/federation/readyz", s.federationInternalReady)
	mux.HandleFunc("GET /internal/v1/federation/actors/{handle}", s.federationActorByHandle)
	mux.HandleFunc("GET /internal/v1/federation/actors/by-id/{user_id}", s.federationActorByID)
	mux.HandleFunc("GET /internal/v1/federation/objects/{post_id}", s.federationObject)
	mux.HandleFunc("POST /internal/v1/federation/remote-follows", s.federationRemoteFollow)
	mux.HandleFunc("POST /internal/v1/federation/remote-follows/undo", s.federationRemoteUnfollow)
	mux.HandleFunc("POST /internal/v1/federation/subscriptions/verify", s.verifyRemoteAuthorSubscription)
	return s.instrument(mux)
}

// instrument records requests for either listener. internalRoutes is served
// only on the Docker-private :8082 listener; only routes() is port-agent public.
func (s *service) instrument(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := requestID(r)
		w.Header().Set("X-Request-ID", id)
		// This server-owned marker distinguishes a genuine Backend response
		// from a provider/proxy 502/503/504 during request-triggered recovery.
		w.Header().Set("X-Testagram-Service", "testagram-api")
		s.requests.Add(1)
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if r.Method == http.MethodPut && r.URL.Path == "/api/media/upload" {
			// The bounded upload gateway may stream up to 500 MiB. Extend only
			// this route socket deadlines; ordinary API requests keep short limits.
			deadline := time.Now().Add(40 * time.Minute)
			controller := http.NewResponseController(recorder)
			if err := controller.SetReadDeadline(deadline); err != nil {
				writeJSON(recorder, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "upload read deadline unavailable"})
				return
			}
			if err := controller.SetWriteDeadline(deadline); err != nil {
				writeJSON(recorder, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "upload write deadline unavailable"})
				return
			}
		}
		handler.ServeHTTP(recorder, r)
		s.recordRequest(normalizedMethod(r.Method), normalizedRoute(r.URL.Path), recorder.status, time.Since(started))
	})
}

func (s *service) publicReplicationProjection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	origin := r.PathValue("origin")
	entityType := r.PathValue("entity_type")
	entityID := r.PathValue("entity_id")
	if !replication.ValidOrigin(origin) ||
		(entityType != "account" && entityType != "post" && entityType != "media") ||
		!replicationReadIdentity.MatchString(entityID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid public projection identity"})
		return
	}
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "projection database unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	var payload string
	var version int64
	var updatedAt time.Time
	err := s.db.QueryRow(ctx, `
		SELECT payload::text, entity_version, updated_at
		FROM platform_replication_projection
		WHERE origin=$1 AND entity_type=$2 AND entity_id=$3 AND tombstoned=FALSE
	`, origin, entityType, entityID).Scan(&payload, &version, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "projection query failed"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(`{"ok":true,"data":{"origin":` + replicationJSONString(origin) + `,"entity_type":` + replicationJSONString(entityType) + `,"entity_id":` + replicationJSONString(entityID) + `,"version":` + strconv.FormatInt(version, 10) + `,"updated_at":` + replicationJSONString(updatedAt.UTC().Format(time.RFC3339Nano)) + `,"payload":` + payload + `}}`))
}

var replicationReadIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func replicationJSONString(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func normalizedRoute(path string) string {
	if strings.HasPrefix(path, "/api/social/") {
		return "/api/social/{route}"
	}
	if strings.HasPrefix(path, "/api/replication/public/") {
		return "/api/replication/public/{origin}/{entity_type}/{entity_id}"
	}
	switch path {
	case "/healthz", "/readyz", "/metrics", "/api/capability",
		"/api/auth/signup", "/api/auth/resend-verification", "/api/auth/verify-email", "/api/auth/login", "/api/auth/forgot-password", "/api/auth/reset-password", "/api/me/profile",
		"/api/media/upload-intent", "/api/media/upload", "/api/media/complete",
		"/api/media/delete", "/api/media/attach", "/api/media/private-download-url",
		"/api/media/list", "/api/media/cdn-download-url", "/internal/media/quarantine", "/internal/cdn/v1/{key...}", "/internal/replication/events":
		return path
	default:
		return "unmatched"
	}
}

func (s *service) allowedOrigins() map[string]struct{} {
	origins := strings.Split(env("ALLOWED_ORIGINS", "https://testagram.site,https://www.testagram.site,http://localhost:5173,http://127.0.0.1:5173"), ",")
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		if origin = strings.TrimSpace(origin); origin != "" {
			allowed[origin] = struct{}{}
		}
	}
	return allowed
}

func (s *service) cors(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "authorization, content-type, idempotency-key, x-application-token, x-verification-session-token, x-identity-approval-token, x-identity-approval-jti, x-request-id, accept")
	w.Header().Set("Access-Control-Max-Age", "600")
	if origin == "" {
		return true // non-browser clients do not use CORS
	}
	if _, ok := s.allowedOrigins()[origin]; !ok {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func errorBody(code, message, requestID string) map[string]any {
	return map[string]any{"ok": false, "data": nil, "error": map[string]string{"code": code, "message": message}, "request_id": requestID}
}

func requestID(r *http.Request) string {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if len(id) > 128 || strings.ContainsAny(id, "\r\n") {
		id = ""
	}
	if id == "" {
		id = fmt.Sprintf("ta-%d", time.Now().UnixNano())
	}
	return id
}

func (s *service) checkCapabilityRateLimit(ctx context.Context, key string, limit int64) (bool, int64, error) {
	if s.db == nil {
		return false, 0, errors.New("rate limit database is unavailable")
	}
	digest := sha256.Sum256([]byte(key))
	bucketHash := hex.EncodeToString(digest[:])
	var attempts int
	var retryAfter int64
	err := s.db.QueryRow(ctx, `
INSERT INTO testagram_auth.rate_limits(action,bucket_hash,window_start,attempts)
VALUES('capability-api',$1,date_trunc('minute',now()),1)
ON CONFLICT(action,bucket_hash,window_start) DO UPDATE
SET attempts=testagram_auth.rate_limits.attempts+1
RETURNING attempts,
  GREATEST(1,CEIL(EXTRACT(EPOCH FROM (date_trunc('minute',now()) + interval '1 minute' - now())))::bigint)`,
		bucketHash).Scan(&attempts, &retryAfter)
	if err != nil {
		return false, 0, err
	}
	if attempts == 1 {
		_, _ = s.db.Exec(ctx, `DELETE FROM testagram_auth.rate_limits
			WHERE action='capability-api' AND window_start < now()-interval '1 day'`)
	}
	return int64(attempts) <= limit, retryAfter, nil
}

func capabilityRateLimitKey(r *http.Request, authorization string) string {
	identity := strings.TrimSpace(authorization)
	if identity == "" {
		identity = strings.TrimSpace(r.Header.Get("X-Real-IP"))
		if identity == "" {
			identity = strings.TrimSpace(r.RemoteAddr)
		}
	}
	sum := sha256.Sum256([]byte(identity))
	return "api:" + hex.EncodeToString(sum[:])
}

// isWriteCapability uses a read allowlist rather than suffix guessing. Capability
// names such as wallet.mpesa.stk_push, calls.end and messages.react are writes
// even though their names do not end in a conventional CRUD suffix. Unknown
// capabilities receive the stricter write budget by default.
func isWriteCapability(capability string) bool {
	switch strings.TrimSpace(capability) {
	case "testagram.capabilities.list",
		"testagram.health.read",
		"testagram.news.trending",
		"testagram.search.unified",
		"testagram.conversations.list",
		"testagram.messages.list",
		"testagram.calls.list",
		"testagram.calls.get",
		"testagram.posts.like.state",
		"testagram.posts.repost.state",
		"testagram.notifications.list",
		"testagram.notifications.rank",
		"testagram.follow_requests.list",
		"testagram.social.profile.resolve",
		"testagram.wallet.mpesa.status",
		"testagram.wallet.balance",
		"testagram.wallet.transactions.list",
		"testagram.wallet.recipient.resolve",
		"testagram.wallet.transfer.status",
		"testagram.audio_spaces.list_live",
		"testagram.audio_spaces.pending_speaker_requests",
		"testagram.audio_spaces.get",
		"testagram.audio_spaces.my_status":
		return false
	default:
		return true
	}
}

func (s *service) capability(w http.ResponseWriter, r *http.Request) {
	var observation *capabilityMetricWriter
	if r.Method != http.MethodOptions {
		observation = &capabilityMetricWriter{
			statusRecorder: statusRecorder{ResponseWriter: w, status: http.StatusOK},
			group:          "other",
		}
		w = observation
		started := time.Now()
		defer func() { s.recordCapability(observation.group, observation.status, time.Since(started)) }()
	}
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	id := requestID(r)

	r.Body = http.MaxBytesReader(w, r.Body, maxCapabilityBody)
	defer r.Body.Close()
	var body capabilityRequest
	if err := decodeSingleJSON(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_JSON", "Request body must contain exactly one valid JSON value within 64 KiB", id))
		return
	}
	if body.Capability == "" || len(body.Capability) > 160 || strings.ContainsAny(body.Capability, "\r\n") {
		writeJSON(w, http.StatusBadRequest, errorBody("CAPABILITY_REQUIRED", "Capability name is required", id))
		return
	}
	if observation != nil {
		observation.group = capabilityGroup(body.Capability)
	}
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	public := body.Capability == "testagram.capabilities.list" ||
		body.Capability == "testagram.health.read" ||
		body.Capability == "testagram.news.trending"
	if !public && !strings.HasPrefix(strings.ToLower(authorization), "bearer ") {
		writeJSON(w, http.StatusUnauthorized, errorBody("AUTH_REQUIRED", "Authentication required", id))
		return
	}
	if body.Input == nil {
		body.Input = map[string]any{}
	}
	if !json.Valid(mustJSON(body.Input)) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_INPUT", "Capability input must be JSON", id))
		return
	}

	limit := int64(120)
	if isWriteCapability(body.Capability) {
		limit = 30
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	allowed, retryAfter, rateErr := s.checkCapabilityRateLimit(ctx, capabilityRateLimitKey(r, authorization), limit)
	cancel()
	if rateErr != nil {
		// Reads may continue during a rate-limit-store outage, but every write
		// fails closed. Never log the caller's identity key.
		s.capabilityRateLimitErrors.Add(1)
		if isWriteCapability(body.Capability) {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("CAPABILITY_RATE_LIMIT_UNAVAILABLE", "Write protection is temporarily unavailable", id))
			return
		}
	} else if !allowed {
		s.rateLimited.Add(1)
		if retryAfter < 1 {
			retryAfter = 1
		}
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
		writeJSON(w, http.StatusTooManyRequests, errorBody("RATE_LIMITED", "Request rate limit exceeded", id))
		return
	}
	if body.Capability == "testagram.search.unified" && s.nativeUnifiedSearch(w, r, id, body.Input) {
		return
	}
	if s.nativeCommunicationCapabilityHardened(w, r, id, body) {
		return
	}
	if s.nativeMPesaCapability(w, r, id, body) {
		return
	}
	if s.nativeWalletSpaceCapability(w, r, id, body) {
		return
	}
	if s.nativeSocialCapability(w, r, id, body) {
		return
	}
	if s.localProductCapability(w, r, id, body) {
		return
	}

	// Fresh-mode capability dispatch is Backend-owned. Unknown capabilities
	// remain explicitly unimplemented until a Testagram-owned handler exists.
	writeJSON(w, http.StatusNotImplemented, errorBody("CAPABILITY_NOT_IMPLEMENTED", "This capability has not yet been migrated to the Testagram Backend", id))
	return
}

// decodeSingleJSON rejects trailing values and non-whitespace bytes after the first
// JSON value. Accepting concatenated JSON documents can cause different layers to
// interpret the same request body differently.
func decodeSingleJSON(r io.Reader, dst any) error {
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body contains multiple JSON values")
		}
		return err
	}
	return nil
}

func mustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		return []byte("!")
	}
	return encoded
}

func runReplicationApplyWorker(ctx context.Context, store *replication.Store) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	applier := replication.ProjectionApplier{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			batchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			applied, err := store.ApplyPendingBatch(batchCtx, 25, applier.Apply)
			cancel()
			if err != nil {
				// Error messages contain operation context only; payloads and secrets
				// are intentionally never logged.
				log.Printf("replication inbox projector failed: %v", err)
				continue
			}
			if applied > 0 {
				log.Printf("replication inbox projector applied %d public projections", applied)
			}
		}
	}
}

func main() {
	addr := env("LISTEN_ADDR", ":8080")
	databaseURL := env("DATABASE_URL", strings.TrimSpace(os.Getenv("NEON_DATABASE_URL")))
	if databaseURL == "" {
		log.Fatal("DATABASE_URL (or NEON_DATABASE_URL) is required")
	}

	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		log.Fatalf("parse DATABASE_URL: %v", err)
	}
	maxConns, parseErr := strconv.ParseInt(env("DB_MAX_CONNS", "10"), 10, 32)
	if parseErr != nil || maxConns < 1 || maxConns > 20 {
		log.Fatal("DB_MAX_CONNS must be an integer from 1 to 20")
	}
	poolConfig.MaxConns = int32(maxConns)
	if poolConfig.MinConns > poolConfig.MaxConns {
		poolConfig.MinConns = poolConfig.MaxConns
	}
	poolConfig.MaxConnLifetime = 30 * time.Minute
	poolConfig.MaxConnIdleTime = 5 * time.Minute
	poolConfig.HealthCheckPeriod = 30 * time.Second

	startupCtx, startupCancel := context.WithTimeout(context.Background(), 5*time.Second)
	db, err := pgxpool.NewWithConfig(startupCtx, poolConfig)
	startupCancel()
	if err != nil {
		log.Fatalf("create database pool: %v", err)
	}
	defer db.Close()

	pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = db.Ping(pingCtx)
	pingCancel()
	if err != nil {
		log.Fatalf("database startup check failed: %v", err)
	}

	var algorithm *algorithmclient.Client
	algorithmURL := strings.TrimSpace(os.Getenv("ALGORITHM_URL"))
	algorithmToken := strings.TrimSpace(os.Getenv("ALGORITHM_INTERNAL_TOKEN"))
	if algorithmURL != "" || algorithmToken != "" {
		if algorithmURL == "" || algorithmToken == "" {
			log.Printf("algorithm integration disabled: ALGORITHM_URL and ALGORITHM_INTERNAL_TOKEN must both be configured")
		} else {
			algorithm, err = algorithmclient.New(algorithmURL, algorithmToken, 1400*time.Millisecond)
			if err != nil {
				log.Fatalf("configure algorithm service: %v", err)
			}
			log.Printf("private Testagram feed ranking integration enabled")
		}
	}
	var federationWorker *federationoutbox.Worker
	var federationOutboxStore *federationoutbox.Store
	var federationAPIClient *federationclient.Client
	federationURL := strings.TrimSpace(os.Getenv("FEDERATION_INTERNAL_URL"))
	federationToken := strings.TrimSpace(os.Getenv("FEDERATION_INTERNAL_TOKEN"))
	if federationURL != "" || federationToken != "" {
		if federationURL == "" || federationToken == "" {
			log.Fatal("FEDERATION_INTERNAL_URL and FEDERATION_INTERNAL_TOKEN must be configured together")
		}
		publisher, federationErr := federationclient.New(federationURL, federationToken, 4*time.Second)
		if federationErr != nil {
			log.Fatalf("configure private Federation publisher: %v", federationErr)
		}
		resolverClient, resolverErr := federationclient.New(federationURL, federationToken, 18*time.Second)
		if resolverErr != nil {
			log.Fatalf("configure private Federation identity resolver: %v", resolverErr)
		}
		federationAPIClient = resolverClient
		outboxStore, storeErr := federationoutbox.NewStore(db)
		if storeErr != nil {
			log.Fatalf("configure transactional Federation outbox: %v", storeErr)
		}
		federationOutboxStore = outboxStore
		federationWorker, err = federationoutbox.NewWorker(outboxStore, publisher, nil)
		if err != nil {
			log.Fatalf("configure Federation outbox worker: %v", err)
		}
		log.Printf("private Federation outbox dispatcher enabled")
	}
	var mediaSigner *media.Signer
	// MEDIA_S3_* is the documented deployment contract. R2_* and legacy MINIO_*
	// variables remain accepted to avoid breaking existing self-hosted installs.
	mediaAccessKey := env("MEDIA_S3_ACCESS_KEY", env("R2_ACCESS_KEY_ID", env("MINIO_MEDIA_ACCESS_KEY", "")))
	mediaSecretKey := env("MEDIA_S3_SECRET_KEY", env("R2_SECRET_ACCESS_KEY", env("MINIO_MEDIA_SECRET_KEY", "")))
	if mediaAccessKey != "" || mediaSecretKey != "" {
		if mediaAccessKey == "" || mediaSecretKey == "" {
			log.Fatal("MEDIA_S3_ACCESS_KEY and MEDIA_S3_SECRET_KEY must be configured together")
		}
		endpoint := env("MEDIA_S3_ENDPOINT", env("R2_S3_ENDPOINT", env("MINIO_PUBLIC_ENDPOINT", "")))
		if endpoint == "" {
			log.Fatal("MEDIA_S3_ENDPOINT must be configured when media storage credentials are set")
		}
		mediaSigner, err = media.NewSigner(media.Config{
			Endpoint:    endpoint,
			SigningHost: env("MEDIA_S3_SIGNING_HOST", env("R2_SIGNING_HOST", env("MINIO_SIGNING_HOST", ""))),
			AccessKey:   mediaAccessKey, SecretKey: mediaSecretKey,
			Region:        env("MEDIA_S3_REGION", env("R2_REGION", env("MINIO_REGION", "auto"))),
			PrivateBucket: env("MEDIA_PRIVATE_BUCKET", env("R2_PRIVATE_BUCKET", env("MINIO_BUCKET", "testagram-private-media"))),
			PublicBucket:  env("MEDIA_PUBLIC_BUCKET", env("R2_PUBLIC_BUCKET", env("PUBLIC_MEDIA_BUCKET", "testagram-public-media"))),
		})
		if err != nil {
			log.Fatalf("configure S3-compatible media signer: %v", err)
		}
		log.Printf("S3-compatible media upload and private download signing enabled")
	}
	var dataCentreMedia *datacentreclient.Client
	var mediaIntentFactory *media.IntentFactory
	freshMediaEnabled := strings.EqualFold(env("FRESH_MEDIA_ENABLED", "false"), "true")
	dataCentreURL := env("DATA_CENTRE_MEDIA_API_URL", "")
	dataCentreToken := env("FRESH_DATA_CENTRE_INTERNAL_TOKEN", "")
	if dataCentreURL != "" || dataCentreToken != "" {
		if dataCentreURL == "" || dataCentreToken == "" {
			log.Fatal("DATA_CENTRE_MEDIA_API_URL and FRESH_DATA_CENTRE_INTERNAL_TOKEN must be configured together")
		}
		dataCentreMedia, err = datacentreclient.New(dataCentreURL, dataCentreToken, &http.Client{Timeout: 10 * time.Second})
		if err != nil || dataCentreMedia == nil {
			log.Fatalf("configure private Data Centre media client: %v", err)
		}
	}
	var platformAPI *platformclient.Client
	platformURL := strings.TrimSpace(os.Getenv("PLATFORM_API_URL"))
	platformToken := strings.TrimSpace(os.Getenv("PLATFORM_INTERNAL_TOKEN"))
	if platformURL != "" || platformToken != "" {
		if platformURL == "" || platformToken == "" {
			log.Fatal("PLATFORM_API_URL and PLATFORM_INTERNAL_TOKEN must be configured together")
		}
		platformAPI, err = platformclient.New(platformURL, platformToken, &http.Client{Timeout: 2 * time.Second})
		if err != nil {
			log.Fatalf("configure private Data Centre platform client: %v", err)
		}
		log.Printf("private Data Centre platform event and audit integration enabled")
	}
	var videoService *videoclient.Client
	if videoURL := env("DATA_CENTRE_VIDEO_API_URL", ""); videoURL != "" {
		videoService, err = videoclient.New(videoURL, nil)
		if err != nil || videoService == nil {
			log.Fatalf("configure private Data Centre video proxy: %v", err)
		}
	}
	identityEvidenceToken := env("IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN", "")
	var identityEvidenceMedia identityEvidenceMediaClient
	if identityEvidenceToken != "" {
		if dataCentreToken != "" && subtle.ConstantTimeCompare([]byte(identityEvidenceToken), []byte(dataCentreToken)) == 1 {
			log.Fatal("IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN must be distinct from FRESH_DATA_CENTRE_INTERNAL_TOKEN")
		}
		if dataCentreURL == "" {
			log.Fatal("IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN requires DATA_CENTRE_MEDIA_API_URL")
		}
		identityEvidenceMedia, err = datacentreclient.NewIdentityEvidenceClient(dataCentreURL, identityEvidenceToken, &http.Client{Timeout: 10 * time.Second})
		if err != nil || identityEvidenceMedia == nil {
			log.Fatalf("configure private identity evidence Data Centre client: %v", err)
		}
	}
	if freshMediaEnabled {
		if dataCentreMedia == nil {
			log.Fatal("FRESH_MEDIA_ENABLED requires DATA_CENTRE_MEDIA_API_URL and FRESH_DATA_CENTRE_INTERNAL_TOKEN")
		}
		mediaIntentFactory, err = media.NewIntentFactory(media.IntentConfig{MaxImageBytes: 25 << 20, MaxVideoBytes: 500 << 20, UploadTTL: 45 * time.Minute})
		if err != nil {
			log.Fatalf("configure Data Centre media upload policy: %v", err)
		}
		log.Printf("private Data Centre media lifecycle enabled for new uploads")
	} else {
		log.Printf("fresh Data Centre media uploads disabled by FRESH_MEDIA_ENABLED=false; existing Data Centre assets remain readable/deletable when the client is configured")
	}
	var cdnMediaAssertions *mediaassertion.Issuer
	cdnAssertionSecret := env("CDN_MEDIA_ASSERTION_SECRET", "")
	cdnMediaBaseURL := strings.TrimRight(env("CDN_MEDIA_BASE_URL", ""), "/")
	cdnOriginAuthToken := env("CDN_ORIGIN_AUTH_TOKEN", "")
	cdnPurger, purgeConfigErr := newCDNPurger(env("CDN_PURGE_URL", ""), env("CDN_PURGE_TOKEN", ""))
	if purgeConfigErr != nil {
		log.Fatalf("configure CDN cache invalidation: %v", purgeConfigErr)
	}
	if cdnMediaBaseURL != "" && cdnPurger == nil {
		log.Fatal("CDN_MEDIA_BASE_URL requires CDN_PURGE_URL and CDN_PURGE_TOKEN so deletion and moderation can invalidate cached media")
	}
	freshMediaInternalToken := env("FRESH_MEDIA_INTERNAL_TOKEN", "")
	if freshMediaInternalToken != "" && len(freshMediaInternalToken) < 32 {
		log.Fatal("FRESH_MEDIA_INTERNAL_TOKEN must contain at least 32 bytes")
	}
	videoMediaInternalToken := env("VIDEO_MEDIA_REGISTRATION_TOKEN", "")
	if videoMediaInternalToken != "" && len(videoMediaInternalToken) < 32 {
		log.Fatal("VIDEO_MEDIA_REGISTRATION_TOKEN must contain at least 32 bytes")
	}
	if cdnAssertionSecret != "" {
		cdnMediaAssertions, err = mediaassertion.New([]byte(cdnAssertionSecret), 0)
		if err != nil {
			log.Fatalf("configure CDN media assertions: %v", err)
		}
		if !strings.HasPrefix(cdnMediaBaseURL, "https://") {
			log.Fatal("CDN_MEDIA_BASE_URL must be an HTTPS URL when CDN_MEDIA_ASSERTION_SECRET is configured")
		}
		if len(cdnOriginAuthToken) < 32 {
			log.Fatal("CDN_ORIGIN_AUTH_TOKEN must contain at least 32 bytes when CDN media assertions are configured")
		}
		log.Printf("viewer-bound CDN media assertions enabled")
	}
	if freshMediaEnabled && (cdnMediaAssertions == nil || cdnMediaBaseURL == "" || len(cdnOriginAuthToken) < 32) {
		log.Fatal("FRESH_MEDIA_ENABLED requires CDN_MEDIA_ASSERTION_SECRET, HTTPS CDN_MEDIA_BASE_URL and CDN_ORIGIN_AUTH_TOKEN; private media must not bypass the CDN origin")
	}
	var virtualStorageManager *virtualstorage.Manager
	var primaryVirtualStorageProvider *virtualstorage.S3Provider
	var mediaReplicator *virtualstorage.Replicator
	mediaReplicationEnabled := strings.EqualFold(env("MEDIA_REPLICATION_ENABLED", "false"), "true")
	virtualStorageEnabled := strings.EqualFold(env("VIRTUAL_STORAGE_ENABLED", "false"), "true")
	if virtualStorageEnabled {
		if mediaSigner == nil {
			log.Fatal("VIRTUAL_STORAGE_ENABLED requires the S3-compatible media credentials and endpoint")
		}
		provider, providerErr := virtualstorage.NewS3Provider(virtualstorage.S3Config{
			Endpoint:    env("MEDIA_S3_ENDPOINT", env("R2_S3_ENDPOINT", env("MINIO_PUBLIC_ENDPOINT", ""))),
			SigningHost: env("MEDIA_S3_SIGNING_HOST", env("R2_SIGNING_HOST", env("MINIO_SIGNING_HOST", ""))),
			AccessKey:   mediaAccessKey, SecretKey: mediaSecretKey,
			Region: env("MEDIA_S3_REGION", env("R2_REGION", env("MINIO_REGION", "auto"))),
			Client: &http.Client{Timeout: 8 * time.Second},
		})
		if providerErr != nil {
			log.Fatalf("configure virtual storage provider: %v", providerErr)
		}
		primaryVirtualStorageProvider = provider
		allowedTypes := map[string]struct{}{
			"image/jpeg": {}, "image/png": {}, "image/webp": {}, "image/gif": {}, "image/avif": {},
			"video/mp4": {}, "video/webm": {},
		}
		virtualStorageManager, err = virtualstorage.New(provider, []virtualstorage.Namespace{
			{Name: "media-private", PhysicalBucket: env("MEDIA_PRIVATE_BUCKET", env("R2_PRIVATE_BUCKET", env("MINIO_BUCKET", "testagram-private-media"))), MaxObjectBytes: 500 << 20, AllowedTypes: allowedTypes, UploadTTL: 10 * time.Minute, DownloadTTL: 5 * time.Minute},
			{Name: "media-public", PhysicalBucket: env("MEDIA_PUBLIC_BUCKET", env("R2_PUBLIC_BUCKET", env("PUBLIC_MEDIA_BUCKET", "testagram-public-media"))), Public: true, MaxObjectBytes: 20 << 20, AllowedTypes: allowedTypes, UploadTTL: 10 * time.Minute, DownloadTTL: 5 * time.Minute},
		})
		if err != nil {
			log.Fatalf("configure virtual storage namespaces: %v", err)
		}
		log.Printf("virtual storage policy manager enabled; new uploads use tenant-scoped object keys")
	}
	if mediaReplicationEnabled {
		if !virtualStorageEnabled || primaryVirtualStorageProvider == nil || virtualStorageManager == nil {
			log.Fatal("MEDIA_REPLICATION_ENABLED=true requires VIRTUAL_STORAGE_ENABLED=true and the Instabox VPS primary S3 provider")
		}
		mediaReplicator, err = configureMediaReplicator(primaryVirtualStorageProvider)
		if err != nil {
			log.Fatalf("configure durable media replication: %v", err)
		}
		var mediaReplicationSchemaReady bool
		err = db.QueryRow(context.Background(), `SELECT
			to_regclass('testagram_media.media_replication_outbox') IS NOT NULL
			AND to_regclass('testagram_media.storage_replicas') IS NOT NULL
		`).Scan(&mediaReplicationSchemaReady)
		if err != nil || !mediaReplicationSchemaReady {
			log.Fatal("MEDIA_REPLICATION_ENABLED requires the media replica ledger and outbox migrations to be applied")
		}
		log.Printf("general media replication worker enabled (Instabox VPS + Cloudflare R2 + Backblaze B2); optional identity evidence remains separately gated in the Data Centre")
	}
	var replicationStore *replication.Store
	var replicationReceiver http.Handler
	replicationApplyEnabled := strings.EqualFold(env("REPLICATION_APPLY_ENABLED", "false"), "true")
	replicationKey := strings.TrimSpace(os.Getenv("REPLICATION_PEER_KEY"))
	replicationPeerOrigin := strings.TrimSpace(os.Getenv("REPLICATION_PEER_ORIGIN"))
	replicationPeerURL := strings.TrimSpace(os.Getenv("REPLICATION_PEER_URL"))
	replicationOrigin := strings.TrimSpace(os.Getenv("REPLICATION_ORIGIN"))
	if replicationKey != "" || replicationPeerOrigin != "" || replicationPeerURL != "" || replicationOrigin != "" {
		if replicationKey == "" || len([]byte(replicationKey)) < 32 {
			log.Fatal("replication configuration requires REPLICATION_PEER_KEY with at least 32 characters")
		}
		replicationStore, err = replication.NewStore(db)
		if err != nil {
			log.Fatalf("configure replication store: %v", err)
		}
		if replicationPeerOrigin != "" {
			receiver, receiverErr := replication.NewQueueReceiver(replicationStore, map[string][]byte{
				replicationPeerOrigin: []byte(replicationKey),
			})
			if receiverErr != nil {
				log.Fatalf("configure replication receiver: %v", receiverErr)
			}
			replicationReceiver = receiver
			log.Printf("authenticated replication inbox enabled")
		}
		if replicationPeerURL != "" {
			if replicationOrigin == "" {
				log.Fatal("REPLICATION_ORIGIN is required when REPLICATION_PEER_URL is set")
			}
			if !replication.ValidOrigin(replicationOrigin) {
				log.Fatal("REPLICATION_ORIGIN must use the Testagram-owned origin namespace")
			}
			if !strings.HasPrefix(replicationPeerURL, "https://") {
				log.Fatal("REPLICATION_PEER_URL must use HTTPS")
			}
			log.Printf("durable replication relay enabled")
		}
	}
	federationBackendToken := federationBackendTokenFromEnv()
	if federationBackendToken != "" && len(federationBackendToken) < 32 {
		log.Fatal("FEDERATION_BACKEND_INTERNAL_TOKEN must contain at least 32 characters")
	}
	// Use the first-party deterministic safety gate. Rule matches are durably
	// routed to the MFA-protected staff review queue; no external moderation
	// vendor or silent publication fallback is part of the runtime.
	federationPublicBaseURL, federationURLerr := normalizeFederationPublicBaseURL(env("FEDERATION_PUBLIC_BASE_URL", "https://federation.testagram.site"))
	if federationURLerr != nil {
		log.Fatalf("configure public Federation origin: %v", federationURLerr)
	}
	edgeRecoveryReadinessToken := strings.TrimSpace(os.Getenv("TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"))
	if edgeRecoveryReadinessToken != "" {
		decoded, decodeErr := hex.DecodeString(edgeRecoveryReadinessToken)
		if decodeErr != nil || len(decoded) != 32 {
			log.Fatal("TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN must be exactly 32 random bytes encoded as 64 hexadecimal characters")
		}
	}
	svc := &service{
		db: db, edgeRecoveryReadinessToken: edgeRecoveryReadinessToken, upstream: &http.Client{Timeout: 8 * time.Second},
		moderation: nativeSocialContentModeration{},
		media:      mediaSigner, mediaIntentFactory: mediaIntentFactory, dataCentreMedia: dataCentreMedia, platformAPI: platformAPI, videoService: videoService, identityEvidenceMedia: identityEvidenceMedia, freshMediaEnabled: freshMediaEnabled, virtualStorage: virtualStorageManager, mediaReplicator: mediaReplicator, algorithm: algorithm,
		cdnMediaAssertions: cdnMediaAssertions, cdnMediaBaseURL: cdnMediaBaseURL, cdnOriginAuthToken: cdnOriginAuthToken, cdnPurger: cdnPurger,
		freshMediaInternalToken: freshMediaInternalToken, videoMediaInternalToken: videoMediaInternalToken,
		federationInternalToken: federationBackendToken, federationOutbox: federationOutboxStore, federationClient: federationAPIClient,
		federationPublicBaseURL: federationPublicBaseURL, replicationReceiver: replicationReceiver,
	}
	svc.identityReviewWebAuthnReady = strings.EqualFold(strings.TrimSpace(os.Getenv("TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED")), "true")
	if svc.identityReviewWebAuthnReady {
		log.Printf("Native identity review policy gate is enabled; each application request must pass live PostgreSQL and Admin Console WebAuthn readiness attestation")
	} else {
		log.Printf("Native identity application intake remains disabled by TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED policy gate")
	}
	internalAddr := env("INTERNAL_LISTEN_ADDR", ":8082")
	server := &http.Server{
		Addr: addr, Handler: svc.routes(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
	internalServer := &http.Server{
		Addr: internalAddr, Handler: svc.internalRoutes(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
	serverErrors := make(chan error, 2)
	go func() {
		log.Printf("Testagram public Backend listening on %s", addr)
		serverErrors <- server.ListenAndServe()
	}()
	go func() {
		log.Printf("Testagram private health/metrics listener on %s", internalAddr)
		serverErrors <- internalServer.ListenAndServe()
	}()

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if strings.EqualFold(env("TESTAGRAM_PUSH_DELIVERY_ENABLED", "false"), "true") {
		pushWorker, pushErr := newPushDeliveryWorker(db)
		if pushErr != nil {
			log.Fatalf("configure native FCM/APNs push dispatcher: %v", pushErr)
		}
		go pushWorker.Run(signalCtx)
		log.Printf("native FCM/APNs push dispatcher enabled with durable per-device attempts")
	} else {
		log.Printf("native push dispatcher remains disabled by TESTAGRAM_PUSH_DELIVERY_ENABLED policy gate")
	}
	go svc.runMediaJanitor(signalCtx)
	if mediaReplicator != nil {
		go runMediaReplicationWorker(signalCtx, db, mediaReplicator)
	}
	if federationWorker != nil {
		go federationWorker.Run(signalCtx)
	}
	go svc.runStorageDeletionWorker(signalCtx)
	go svc.runStorageCleanupWorker(signalCtx)
	if svc.identityEvidenceStorageConfigured() {
		go svc.runIdentityEvidenceRetentionWorker(signalCtx)
	} else {
		log.Printf("identity evidence retention worker remains stopped; optional identity-evidence storage is disabled")
	}
	go svc.runMailOutboxWorker(signalCtx)

	if bounceAddr := strings.TrimSpace(os.Getenv("TESTAGRAM_MAIL_BOUNCE_LISTEN_ADDR")); bounceAddr != "" {
		if err := startNativeBounceSMTP(signalCtx, db, bounceAddr); err != nil {
			log.Fatalf("start Testagram native mail feedback receiver: %v", err)
		}
		log.Printf("Testagram native SMTP feedback receiver listening on %s", bounceAddr)
	}
	if replicationApplyEnabled {
		if replicationStore == nil {
			log.Fatal("REPLICATION_APPLY_ENABLED requires replication configuration and database access")
		}
		log.Printf("replication public-projection worker enabled")
		go runReplicationApplyWorker(signalCtx, replicationStore)
	}
	if replicationStore != nil && replicationPeerURL != "" {
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			}}
			for {
				select {
				case <-signalCtx.Done():
					return
				case <-ticker.C:
					ctx, cancel := context.WithTimeout(signalCtx, 8*time.Minute)
					err := replicationStore.RelayOnce(ctx, client, replicationPeerURL, replicationOrigin, []byte(replicationKey), 50)
					cancel()
					if err != nil {
						// Avoid logging peer response bodies, event payloads, or key material.
						log.Printf("replication relay batch encountered retryable failures")
					}
				}
			}
		}()
	}
	select {
	case err := <-serverErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP server failed: %v", err)
		}
	case <-signalCtx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, listener := range []*http.Server{server, internalServer} {
			if err := listener.Shutdown(shutdownCtx); err != nil {
				log.Printf("graceful HTTP shutdown failed: %v", err)
				_ = listener.Close()
			}
		}
	}
}

// nativeAuthReadinessSchema confirms that the relations used by native login,
// session creation and the first authenticated profile read are present and
// readable by the configured PostgreSQL application role. The names are
// compile-time constants, never request-derived SQL identifiers.
func nativeAuthReadinessRelations() []string {
	return []string{
		"testagram_auth.identities",
		"testagram_auth.sessions",
		"testagram_auth.rate_limits",
		"testagram_auth.security_audit",
		"testagram_local.accounts",
	}
}

func nativeAuthReadinessSchema(ctx context.Context, db *pgxpool.Pool) error {
	for _, relation := range nativeAuthReadinessRelations() {
		rows, err := db.Query(ctx, "SELECT 1 FROM "+relation+" LIMIT 0")
		if err != nil {
			return fmt.Errorf("required native-auth relation %s is unavailable: %w", relation, err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("required native-auth relation %s could not be read: %w", relation, err)
		}
	}
	return nil
}
