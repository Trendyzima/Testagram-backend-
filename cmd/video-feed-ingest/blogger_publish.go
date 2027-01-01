package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
		"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxBloggerPublishRequestBytes = 128 << 10
	maxBloggerPublishResponseBytes = 256 << 10
	maxBloggerPublishTokenBytes = 4096
	maxBloggerPublishTitleBytes = 300
	maxBloggerPublishContentBytes = 100_000
	maxBloggerPublishMetadataBytes = 32 << 10
	maxBloggerPublishLabels = 20
	maxBloggerPublishPages = 20
	maxBloggerPublishPageSize = 500
)

var bloggerPublishKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
var bloggerPostIDPattern = regexp.MustCompile(`^[0-9]{5,30}$`)

type bloggerPublishRequest struct {
	AccessToken    string   `json:"access_token"`
	BlogID         string   `json:"blog_id"`
	IdempotencyKey string   `json:"idempotency_key"`
	Title          string   `json:"title"`
	Content        string   `json:"content"`
	Labels         []string `json:"labels"`
	Draft          bool     `json:"draft"`
	CustomMetadata string   `json:"custom_metadata"`
	SourcePostID   string   `json:"source_post_id,omitempty"`
}

type bloggerPublishReceipt struct {
	ID           string `json:"id"`
	URL          string `json:"url,omitempty"`
	Title        string `json:"title"`
	Draft        bool   `json:"draft"`
	Published    bool   `json:"published"`
	PublishStatus string `json:"publishStatus"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	FailureStage string `json:"failureStage,omitempty"`
	Error        string `json:"error,omitempty"`
	RetryAfter   string `json:"retryAfter,omitempty"`
}

type bloggerPublishState struct {
	Version       int       `json:"version"`
	OperationHash string    `json:"operation_hash"`
	BlogHash      string    `json:"blog_hash"`
	Status        string    `json:"status"`
	PostID        string    `json:"post_id,omitempty"`
	PostURL       string    `json:"post_url,omitempty"`
	Title         string    `json:"title,omitempty"`
	Draft         bool      `json:"draft,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type bloggerPostList struct {
	Items         []bloggerProviderPost `json:"items"`
	NextPageToken string                `json:"nextPageToken"`
}

type bloggerProviderPost struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	Content      string `json:"content"`
	Published    string `json:"published"`
	Status       string `json:"status"`
	CustomMetaData string `json:"customMetaData"`
	Blog         struct { ID string `json:"id"` } `json:"blog"`
}

func (s *Server) bloggerPublishHandler() http.Handler {
	return http.HandlerFunc(s.handleBloggerPublish)
}

func (s *Server) handleBloggerPublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/publish" {
		http.NotFound(w, r)
		return
	}
	if s.publishNonceStore == nil || s.cfg.BloggerPublishStateDir == "" {
		writeBloggerPublishJSON(w, http.StatusServiceUnavailable, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "publisher not configured"})
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		writeBloggerPublishJSON(w, http.StatusUnsupportedMediaType, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "unsupported content type"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBloggerPublishRequestBytes+1))
	if err != nil || len(body) > maxBloggerPublishRequestBytes {
		writeBloggerPublishJSON(w, http.StatusRequestEntityTooLarge, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "request too large"})
		return
	}
	now := time.Now()
	if !s.authenticateBloggerPublisher(r, body, now) {
		writeBloggerPublishJSON(w, http.StatusUnauthorized, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "unauthorized"})
		return
	}
	var input bloggerPublishRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !validBloggerPublishRequest(input) {
		writeBloggerPublishJSON(w, http.StatusBadRequest, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "invalid publish request"})
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		writeBloggerPublishJSON(w, http.StatusBadRequest, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "invalid publish request"})
		return
	}
	select {
	case s.publishSem <- struct{}{}:
		defer func() { <-s.publishSem }()
	default:
		w.Header().Set("Retry-After", "30")
		writeBloggerPublishJSON(w, http.StatusTooManyRequests, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "relay capacity exhausted"})
		return
	}
	receipt, status := s.publishToBlogger(r.Context(), input)
	writeBloggerPublishJSON(w, status, receipt)
}

func validBloggerPublishRequest(input bloggerPublishRequest) bool {
	if !blogIDPattern.MatchString(input.BlogID) || !bloggerPublishKeyPattern.MatchString(input.IdempotencyKey) ||
		len(input.AccessToken) == 0 || len(input.AccessToken) > maxBloggerPublishTokenBytes ||
		strings.TrimSpace(input.Title) == "" || len(input.Title) > maxBloggerPublishTitleBytes ||
		strings.TrimSpace(input.Content) == "" || len(input.Content) > maxBloggerPublishContentBytes ||
		len(input.Labels) > maxBloggerPublishLabels || len(input.CustomMetadata) == 0 ||
		len(input.CustomMetadata) > maxBloggerPublishMetadataBytes ||
		(input.SourcePostID != "" && !bloggerPostIDPattern.MatchString(input.SourcePostID)) {
		return false
	}
	var metadata map[string]any
	if json.Unmarshal([]byte(input.CustomMetadata), &metadata) != nil || metadata["blueskiPublishKey"] != input.IdempotencyKey {
		return false
	}
	for _, label := range input.Labels {
		if len(label) > 200 || strings.ContainsAny(label, "\r\n") {
			return false
		}
	}
	return true
}

func writeBloggerPublishJSON(w http.ResponseWriter, status int, value bloggerPublishReceipt) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) authenticateBloggerPublisher(r *http.Request, body []byte, now time.Time) bool {
	if len(s.cfg.BloggerPublishHMACSecret) < 32 || s.publishNonceStore == nil ||
		subtleStringEqual(r.Header.Get("CF-Access-Client-Id"), s.cfg.BloggerPublishAccessClientID) == false ||
		subtleStringEqual(r.Header.Get("CF-Access-Client-Secret"), s.cfg.BloggerPublishAccessClientSecret) == false {
		return false
	}
	timestamp := r.Header.Get("X-Testagram-Timestamp")
	nonce := r.Header.Get("X-Testagram-Nonce")
	if !regexp.MustCompile(`^[0-9]{10}package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
		"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxBloggerPublishRequestBytes = 128 << 10
	maxBloggerPublishResponseBytes = 256 << 10
	maxBloggerPublishTokenBytes = 4096
	maxBloggerPublishTitleBytes = 300
	maxBloggerPublishContentBytes = 100_000
	maxBloggerPublishMetadataBytes = 32 << 10
	maxBloggerPublishLabels = 20
	maxBloggerPublishPages = 20
	maxBloggerPublishPageSize = 500
)

var bloggerPublishKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
var bloggerPostIDPattern = regexp.MustCompile(`^[0-9]{5,30}$`)

type bloggerPublishRequest struct {
	AccessToken    string   `json:"access_token"`
	BlogID         string   `json:"blog_id"`
	IdempotencyKey string   `json:"idempotency_key"`
	Title          string   `json:"title"`
	Content        string   `json:"content"`
	Labels         []string `json:"labels"`
	Draft          bool     `json:"draft"`
	CustomMetadata string   `json:"custom_metadata"`
	SourcePostID   string   `json:"source_post_id,omitempty"`
}

type bloggerPublishReceipt struct {
	ID           string `json:"id"`
	URL          string `json:"url,omitempty"`
	Title        string `json:"title"`
	Draft        bool   `json:"draft"`
	Published    bool   `json:"published"`
	PublishStatus string `json:"publishStatus"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	FailureStage string `json:"failureStage,omitempty"`
	Error        string `json:"error,omitempty"`
}

type bloggerPublishState struct {
	Version       int       `json:"version"`
	OperationHash string    `json:"operation_hash"`
	BlogHash      string    `json:"blog_hash"`
	Status        string    `json:"status"`
	PostID        string    `json:"post_id,omitempty"`
	PostURL       string    `json:"post_url,omitempty"`
	Title         string    `json:"title,omitempty"`
	Draft         bool      `json:"draft,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type bloggerPostList struct {
	Items         []bloggerProviderPost `json:"items"`
	NextPageToken string                `json:"nextPageToken"`
}

type bloggerProviderPost struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	Content      string `json:"content"`
	Published    string `json:"published"`
	Status       string `json:"status"`
	CustomMetaData string `json:"customMetaData"`
	Blog         struct { ID string `json:"id"` } `json:"blog"`
}

func (s *Server) bloggerPublishHandler() http.Handler {
	return http.HandlerFunc(s.handleBloggerPublish)
}

func (s *Server) handleBloggerPublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/publish" {
		http.NotFound(w, r)
		return
	}
	if s.publishNonceStore == nil || s.cfg.BloggerPublishStateDir == "" {
		writeBloggerPublishJSON(w, http.StatusServiceUnavailable, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "publisher not configured"})
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		writeBloggerPublishJSON(w, http.StatusUnsupportedMediaType, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "unsupported content type"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBloggerPublishRequestBytes+1))
	if err != nil || len(body) > maxBloggerPublishRequestBytes {
		writeBloggerPublishJSON(w, http.StatusRequestEntityTooLarge, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "request too large"})
		return
	}
	now := time.Now()
	if !s.authenticateBloggerPublisher(r, body, now) {
		writeBloggerPublishJSON(w, http.StatusUnauthorized, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "unauthorized"})
		return
	}
	var input bloggerPublishRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !validBloggerPublishRequest(input) {
		writeBloggerPublishJSON(w, http.StatusBadRequest, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "invalid publish request"})
		return
	}
	select {
	case s.publishSem <- struct{}{}:
		defer func() { <-s.publishSem }()
	default:
		w.Header().Set("Retry-After", "30")
		writeBloggerPublishJSON(w, http.StatusTooManyRequests, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "relay capacity exhausted"})
		return
	}
	receipt, status := s.publishToBlogger(r.Context(), input)
	writeBloggerPublishJSON(w, status, receipt)
}

func validBloggerPublishRequest(input bloggerPublishRequest) bool {
	if !blogIDPattern.MatchString(input.BlogID) || !bloggerPublishKeyPattern.MatchString(input.IdempotencyKey) ||
		len(input.AccessToken) == 0 || len(input.AccessToken) > maxBloggerPublishTokenBytes ||
		strings.TrimSpace(input.Title) == "" || len(input.Title) > maxBloggerPublishTitleBytes ||
		strings.TrimSpace(input.Content) == "" || len(input.Content) > maxBloggerPublishContentBytes ||
		len(input.Labels) > maxBloggerPublishLabels || len(input.CustomMetadata) == 0 ||
		len(input.CustomMetadata) > maxBloggerPublishMetadataBytes ||
		(input.SourcePostID != "" && !bloggerPostIDPattern.MatchString(input.SourcePostID)) {
		return false
	}
	var metadata map[string]any
	if json.Unmarshal([]byte(input.CustomMetadata), &metadata) != nil || metadata["blueskiPublishKey"] != input.IdempotencyKey {
		return false
	}
	for _, label := range input.Labels {
		if len(label) > 200 || strings.ContainsAny(label, "\r\n") {
			return false
		}
	}
	return true
}

func writeBloggerPublishJSON(w http.ResponseWriter, status int, value bloggerPublishReceipt) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) authenticateBloggerPublisher(r *http.Request, body []byte, now time.Time) bool {
	if len(s.cfg.BloggerPublishHMACSecret) < 32 || s.publishNonceStore == nil ||
		subtleStringEqual(r.Header.Get("CF-Access-Client-Id"), s.cfg.BloggerPublishAccessClientID) == false ||
		subtleStringEqual(r.Header.Get("CF-Access-Client-Secret"), s.cfg.BloggerPublishAccessClientSecret) == false {
		return false
	}
	).MatchString(timestamp) || !regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
		"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxBloggerPublishRequestBytes = 128 << 10
	maxBloggerPublishResponseBytes = 256 << 10
	maxBloggerPublishTokenBytes = 4096
	maxBloggerPublishTitleBytes = 300
	maxBloggerPublishContentBytes = 100_000
	maxBloggerPublishMetadataBytes = 32 << 10
	maxBloggerPublishLabels = 20
	maxBloggerPublishPages = 20
	maxBloggerPublishPageSize = 500
)

var bloggerPublishKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
var bloggerPostIDPattern = regexp.MustCompile(`^[0-9]{5,30}$`)

type bloggerPublishRequest struct {
	AccessToken    string   `json:"access_token"`
	BlogID         string   `json:"blog_id"`
	IdempotencyKey string   `json:"idempotency_key"`
	Title          string   `json:"title"`
	Content        string   `json:"content"`
	Labels         []string `json:"labels"`
	Draft          bool     `json:"draft"`
	CustomMetadata string   `json:"custom_metadata"`
	SourcePostID   string   `json:"source_post_id,omitempty"`
}

type bloggerPublishReceipt struct {
	ID           string `json:"id"`
	URL          string `json:"url,omitempty"`
	Title        string `json:"title"`
	Draft        bool   `json:"draft"`
	Published    bool   `json:"published"`
	PublishStatus string `json:"publishStatus"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	FailureStage string `json:"failureStage,omitempty"`
	Error        string `json:"error,omitempty"`
}

type bloggerPublishState struct {
	Version       int       `json:"version"`
	OperationHash string    `json:"operation_hash"`
	BlogHash      string    `json:"blog_hash"`
	Status        string    `json:"status"`
	PostID        string    `json:"post_id,omitempty"`
	PostURL       string    `json:"post_url,omitempty"`
	Title         string    `json:"title,omitempty"`
	Draft         bool      `json:"draft,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type bloggerPostList struct {
	Items         []bloggerProviderPost `json:"items"`
	NextPageToken string                `json:"nextPageToken"`
}

type bloggerProviderPost struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	Content      string `json:"content"`
	Published    string `json:"published"`
	Status       string `json:"status"`
	CustomMetaData string `json:"customMetaData"`
	Blog         struct { ID string `json:"id"` } `json:"blog"`
}

func (s *Server) bloggerPublishHandler() http.Handler {
	return http.HandlerFunc(s.handleBloggerPublish)
}

func (s *Server) handleBloggerPublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/publish" {
		http.NotFound(w, r)
		return
	}
	if s.publishNonceStore == nil || s.cfg.BloggerPublishStateDir == "" {
		writeBloggerPublishJSON(w, http.StatusServiceUnavailable, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "publisher not configured"})
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		writeBloggerPublishJSON(w, http.StatusUnsupportedMediaType, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "unsupported content type"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBloggerPublishRequestBytes+1))
	if err != nil || len(body) > maxBloggerPublishRequestBytes {
		writeBloggerPublishJSON(w, http.StatusRequestEntityTooLarge, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "request too large"})
		return
	}
	now := time.Now()
	if !s.authenticateBloggerPublisher(r, body, now) {
		writeBloggerPublishJSON(w, http.StatusUnauthorized, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "unauthorized"})
		return
	}
	var input bloggerPublishRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !validBloggerPublishRequest(input) {
		writeBloggerPublishJSON(w, http.StatusBadRequest, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "invalid publish request"})
		return
	}
	select {
	case s.publishSem <- struct{}{}:
		defer func() { <-s.publishSem }()
	default:
		w.Header().Set("Retry-After", "30")
		writeBloggerPublishJSON(w, http.StatusTooManyRequests, bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "relay capacity exhausted"})
		return
	}
	receipt, status := s.publishToBlogger(r.Context(), input)
	writeBloggerPublishJSON(w, status, receipt)
}

func validBloggerPublishRequest(input bloggerPublishRequest) bool {
	if !blogIDPattern.MatchString(input.BlogID) || !bloggerPublishKeyPattern.MatchString(input.IdempotencyKey) ||
		len(input.AccessToken) == 0 || len(input.AccessToken) > maxBloggerPublishTokenBytes ||
		strings.TrimSpace(input.Title) == "" || len(input.Title) > maxBloggerPublishTitleBytes ||
		strings.TrimSpace(input.Content) == "" || len(input.Content) > maxBloggerPublishContentBytes ||
		len(input.Labels) > maxBloggerPublishLabels || len(input.CustomMetadata) == 0 ||
		len(input.CustomMetadata) > maxBloggerPublishMetadataBytes ||
		(input.SourcePostID != "" && !bloggerPostIDPattern.MatchString(input.SourcePostID)) {
		return false
	}
	var metadata map[string]any
	if json.Unmarshal([]byte(input.CustomMetadata), &metadata) != nil || metadata["blueskiPublishKey"] != input.IdempotencyKey {
		return false
	}
	for _, label := range input.Labels {
		if len(label) > 200 || strings.ContainsAny(label, "\r\n") {
			return false
		}
	}
	return true
}

func writeBloggerPublishJSON(w http.ResponseWriter, status int, value bloggerPublishReceipt) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) authenticateBloggerPublisher(r *http.Request, body []byte, now time.Time) bool {
	if len(s.cfg.BloggerPublishHMACSecret) < 32 || s.publishNonceStore == nil ||
		subtleStringEqual(r.Header.Get("CF-Access-Client-Id"), s.cfg.BloggerPublishAccessClientID) == false ||
		subtleStringEqual(r.Header.Get("CF-Access-Client-Secret"), s.cfg.BloggerPublishAccessClientSecret) == false {
		return false
	}
	).MatchString(nonce) { return false }
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	requestTime := time.Unix(unix, 0)
	if requestTime.Before(now.Add(-signatureSkew)) || requestTime.After(now.Add(signatureSkew)) {
		return false
	}
	provided := strings.ToLower(r.Header.Get("X-Testagram-Signature"))
	if len(provided) != sha256.Size*2 {
		return false
	}
	expected := videoIngestRequestSignature(s.cfg.BloggerPublishHMACSecret, r.Method, r.URL.Path, timestamp, nonce, body)
	if !hmac.Equal([]byte(provided), []byte(expected)) {
		return false
	}
	return s.publishNonceStore.consume(nonce, requestTime.Add(signatureSkew), now)
}

func subtleStringEqual(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	return hmac.Equal([]byte(left), []byte(right))
}

func (s *Server) publishToBlogger(ctx context.Context, input bloggerPublishRequest) (bloggerPublishReceipt, int) {
	operationHash := sha256.Sum256([]byte(input.BlogID + "\n" + input.IdempotencyKey))
	blogHash := sha256.Sum256([]byte(input.BlogID))
	statePath := filepath.Join(s.cfg.BloggerPublishStateDir, hex.EncodeToString(operationHash[:])+".json")
	state := bloggerPublishState{
		Version: 1, OperationHash: hex.EncodeToString(operationHash[:]), BlogHash: hex.EncodeToString(blogHash[:]),
		Status: "started", UpdatedAt: time.Now().UTC(),
	}
	created, existing, err := createBloggerPublishState(statePath, state)
	if err != nil {
		return bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "relay", Error: "relay state unavailable"}, http.StatusServiceUnavailable
	}
	if !created {
		if existing.OperationHash != state.OperationHash || existing.BlogHash != state.BlogHash || existing.Version != 1 {
			return bloggerPublishReceipt{PublishStatus: "unknown", Error: "operation state conflict"}, http.StatusConflict
		}
		if existing.Status == "completed" {
			return bloggerPublishReceipt{ID: existing.PostID, URL: existing.PostURL, Title: existing.Title, Draft: existing.Draft, Published: !existing.Draft, PublishStatus: "succeeded", Duplicate: true}, http.StatusOK
		}
		// A prior request may have reached Blogger. Reconcile, but never issue a
		// second insert merely because the first process or response disappeared.
		if input.SourcePostID != "" {
			post, found, lookupErr := s.getBloggerPost(ctx, input.AccessToken, input.BlogID, input.SourcePostID)
			if lookupErr == nil && found && (post.Blog.ID == "" || post.Blog.ID == input.BlogID) && bloggerPostHasOperation(post, input.IdempotencyKey) {
				if !input.Draft && post.Published == "" {
					if err := s.bloggerRequest(ctx, input.AccessToken, http.MethodPost, "blogs/"+url.PathEscape(input.BlogID)+"/posts/"+url.PathEscape(input.SourcePostID)+"/publish", nil, &post); err != nil { return classifyBloggerPublishError(err) }
				}
				return s.completeBloggerPublishState(statePath, state, post, input.Draft)
			}
		} else {
			post, found, scanErr := s.findBloggerOperation(ctx, input.AccessToken, input.BlogID, input.IdempotencyKey)
			if scanErr == nil && found {
				return s.completeBloggerPublishState(statePath, state, post, input.Draft)
			}
		}
		return bloggerPublishReceipt{PublishStatus: "unknown", Error: "previous provider attempt requires reconciliation; no second insert was issued"}, http.StatusConflict
	}

	if input.SourcePostID != "" {
		post, found, lookupErr := s.getBloggerPost(ctx, input.AccessToken, input.BlogID, input.SourcePostID)
		if lookupErr != nil || !found {
			if lookupErr != nil { clearBloggerPublishState(statePath) }
			return bloggerPublishReceipt{PublishStatus: "unknown", FailureStage: "provider", Error: "source post could not be verified"}, http.StatusBadGateway
		}
		if post.Blog.ID != "" && post.Blog.ID != input.BlogID {
			return bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "provider", Error: "source post blog mismatch"}, http.StatusConflict
		}
		patch := map[string]any{
			"id": input.SourcePostID, "blog": map[string]string{"id": input.BlogID},
			"title": input.Title, "content": input.Content, "labels": input.Labels,
			"customMetaData": input.CustomMetadata,
		}
		if err := s.bloggerRequest(ctx, input.AccessToken, http.MethodPatch,
			"blogs/"+url.PathEscape(input.BlogID)+"/posts/"+url.PathEscape(input.SourcePostID), patch, &post); err != nil {
			if !isAmbiguousBloggerError(err) { clearBloggerPublishState(statePath) }
			return classifyBloggerPublishError(err)
		}
		if !input.Draft {
			if err := s.bloggerRequest(ctx, input.AccessToken, http.MethodPost,
				"blogs/"+url.PathEscape(input.BlogID)+"/posts/"+url.PathEscape(input.SourcePostID)+"/publish", nil, &post); err != nil {
				if !isAmbiguousBloggerError(err) { clearBloggerPublishState(statePath) }
				return classifyBloggerPublishError(err)
			}
		}
	} else {
		existing, found, scanErr := s.findBloggerOperation(ctx, input.AccessToken, input.BlogID, input.IdempotencyKey)
		if scanErr != nil {
			clearBloggerPublishState(statePath)
			return bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "provider", Error: "complete duplicate scan could not be established"}, http.StatusBadGateway
		}
		if found {
			return s.completeBloggerPublishState(statePath, state, existing, input.Draft)
		}
		post := map[string]any{
			"kind": "blogger#post", "title": input.Title, "content": input.Content,
			"labels": input.Labels, "customMetaData": input.CustomMetadata,
		}
		if input.Draft {
			post["isDraft"] = true
		}
		var createdPost bloggerProviderPost
		if err := s.bloggerRequest(ctx, input.AccessToken, http.MethodPost,
			"blogs/"+url.PathEscape(input.BlogID)+"/posts/", post, &createdPost); err != nil {
			if !isAmbiguousBloggerError(err) { clearBloggerPublishState(statePath) }
			return classifyBloggerPublishError(err)
		}
		return s.completeBloggerPublishState(statePath, state, createdPost, input.Draft)
	}
	return s.completeBloggerPublishState(statePath, state, post, input.Draft)
}

func classifyBloggerPublishError(err error) (bloggerPublishReceipt, int) {
	var providerErr *bloggerProviderError
	if errors.As(err, &providerErr) {
		if providerErr.Status == http.StatusTooManyRequests {
			return bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "provider", Error: "Blogger provider quota exhausted", RetryAfter: providerErr.RetryAfter}, http.StatusTooManyRequests
		}
		if providerErr.Ambiguous {
			return bloggerPublishReceipt{PublishStatus: "unknown", FailureStage: "provider", Error: "Blogger outcome is unknown; reconcile before retrying"}, http.StatusBadGateway
		}
		return bloggerPublishReceipt{PublishStatus: "failed", FailureStage: "provider", Error: "Blogger rejected the publish request"}, http.StatusBadGateway
	}
	return bloggerPublishReceipt{PublishStatus: "unknown", FailureStage: "provider", Error: "Blogger outcome is unknown; reconcile before retrying"}, http.StatusBadGateway
}

type bloggerProviderError struct {
	Status     int
	Ambiguous  bool
	RetryAfter string
}

func (e *bloggerProviderError) Error() string { return "Blogger provider request failed" }

func safeRetryAfter(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 64 || strings.ContainsAny(value, "\r\n") { return "" }
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 && seconds <= 86400 { return value }
	if parsed, err := http.ParseTime(value); err == nil && parsed.After(time.Now().Add(-time.Minute)) { return value }
	return ""
}

func isAmbiguousBloggerError(err error) bool {
	var providerErr *bloggerProviderError
	return errors.As(err, &providerErr) && providerErr.Ambiguous
}

func clearBloggerPublishState(path string) { _ = os.Remove(path) }

func (s *Server) bloggerRequest(ctx context.Context, token, method, path string, payload any, target any) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://www.googleapis.com/blogger/v3/"+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := s.bloggerPublishClient.Do(request)
	if err != nil {
		return &bloggerProviderError{Ambiguous: method == http.MethodPost || method == http.MethodPatch}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBloggerPublishResponseBytes+1))
	if err != nil || len(raw) > maxBloggerPublishResponseBytes {
		return &bloggerProviderError{Status: response.StatusCode, Ambiguous: method == http.MethodPost || method == http.MethodPatch}
	}
	if response.StatusCode == http.StatusTooManyRequests {
		return &bloggerProviderError{Status: response.StatusCode, RetryAfter: safeRetryAfter(response.Header.Get("Retry-After"))}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &bloggerProviderError{Status: response.StatusCode, Ambiguous: (method == http.MethodPost || method == http.MethodPatch) && response.StatusCode >= 500}
	}
	if target != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, target); err != nil {
			return &bloggerProviderError{Status: response.StatusCode, Ambiguous: method == http.MethodPost || method == http.MethodPatch}
		}
	}
	return nil
}

func (s *Server) getBloggerPost(ctx context.Context, token, blogID, postID string) (bloggerProviderPost, bool, error) {
	var post bloggerProviderPost
	err := s.bloggerRequest(ctx, token, http.MethodGet,
		"blogs/"+url.PathEscape(blogID)+"/posts/"+url.PathEscape(postID), nil, &post)
	if err != nil {
		var providerErr *bloggerProviderError
		if errors.As(err, &providerErr) && providerErr.Status == http.StatusNotFound {
			return post, false, nil
		}
		return post, false, err
	}
	return post, true, nil
}

func (s *Server) findBloggerOperation(ctx context.Context, token, blogID, key string) (bloggerProviderPost, bool, error) {
	var match bloggerProviderPost
	matches := 0
	pageToken := ""
	for page := 0; page < maxBloggerPublishPages; page++ {
		path := "blogs/"+url.PathEscape(blogID)+"/posts?status=all&fetchBodies=false&maxResults="+strconv.Itoa(maxBloggerPublishPageSize)
		if pageToken != "" {
			path += "&pageToken="+url.QueryEscape(pageToken)
		}
		var listing bloggerPostList
		if err := s.bloggerRequest(ctx, token, http.MethodGet, path, nil, &listing); err != nil {
			return match, false, err
		}
		for _, post := range listing.Items {
			if post.Blog.ID != "" && post.Blog.ID != blogID {
				return bloggerProviderPost{}, false, errors.New("Blogger returned a post bound to another blog")
			}
			if bloggerPostHasOperation(post, key) {
				matches++
				match = post
				if matches > 1 {
					return bloggerProviderPost{}, false, errors.New("multiple Blogger posts share the operation key")
				}
			}
		}
		if listing.NextPageToken == "" {
			if matches == 1 {
				return match, true, nil
			}
			return match, false, nil
		}
		pageToken = listing.NextPageToken
	}
	return bloggerProviderPost{}, false, errors.New("Blogger duplicate scan exceeded its bounded page count")
}

func bloggerPostHasOperation(post bloggerProviderPost, key string) bool {
	var metadata map[string]any
	if json.Unmarshal([]byte(post.CustomMetaData), &metadata) != nil {
		return false
	}
	return metadata["blueskiPublishKey"] == key
}

func (s *Server) completeBloggerPublishState(path string, state bloggerPublishState, post bloggerProviderPost, draft bool) (bloggerPublishReceipt, int) {
	if !bloggerPostIDPattern.MatchString(post.ID) {
		return bloggerPublishReceipt{PublishStatus: "unknown", Error: "Blogger returned an invalid post identity"}, http.StatusBadGateway
	}
	parsed, err := url.Parse(post.URL)
	if !draft && (err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Password != "" || parsed.Port() != "") {
		return bloggerPublishReceipt{PublishStatus: "unknown", Error: "Blogger returned an unsafe post URL"}, http.StatusBadGateway
	}
	state.Status = "completed"
	state.PostID = post.ID
	state.PostURL = post.URL
	state.Title = post.Title
	state.Draft = draft
	state.UpdatedAt = time.Now().UTC()
	if err := replaceBloggerPublishState(path, state); err != nil {
		return bloggerPublishReceipt{PublishStatus: "unknown", Error: "Blogger confirmed publication but relay receipt persistence failed"}, http.StatusServiceUnavailable
	}
	return bloggerPublishReceipt{ID: post.ID, URL: post.URL, Title: post.Title, Draft: draft, Published: !draft, PublishStatus: "succeeded"}, http.StatusOK
}


func createBloggerPublishState(path string, state bloggerPublishState) (bool, bloggerPublishState, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil { return false, bloggerPublishState{}, err }
	entries, err := os.ReadDir(dir)
	if err != nil { return false, bloggerPublishState{}, err }
	active := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") { continue }
		entryPath := filepath.Join(dir, entry.Name())
		raw, readErr := os.ReadFile(entryPath)
		if readErr != nil { return false, bloggerPublishState{}, readErr }
		var existing bloggerPublishState
		if json.Unmarshal(raw, &existing) != nil { return false, bloggerPublishState{}, errors.New("invalid publisher operation state") }
		if existing.Status == "completed" && time.Since(existing.UpdatedAt) > 30*24*time.Hour {
			_ = os.Remove(entryPath)
			continue
		}
		active++
	}
	if active >= 10000 { return false, bloggerPublishState{}, errors.New("publisher operation state capacity reached") }
	raw, err := json.Marshal(state)
	if err != nil { return false, bloggerPublishState{}, err }
	tmp, err := os.CreateTemp(dir, ".publish-state-*.tmp")
	if err != nil { return false, bloggerPublishState{}, err }
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil { tmp.Close(); return false, bloggerPublishState{}, err }
	if _, err := tmp.Write(raw); err != nil { tmp.Close(); return false, bloggerPublishState{}, err }
	if err := tmp.Sync(); err != nil { tmp.Close(); return false, bloggerPublishState{}, err }
	if err := tmp.Close(); err != nil { return false, bloggerPublishState{}, err }
	if err := os.Link(tmpName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			existingRaw, readErr := os.ReadFile(path)
			if readErr != nil { return false, bloggerPublishState{}, readErr }
			var existing bloggerPublishState
			if json.Unmarshal(existingRaw, &existing) != nil { return false, bloggerPublishState{}, errors.New("invalid publisher operation state") }
			return false, existing, nil
		}
		return false, bloggerPublishState{}, err
	}
	directory, err := os.Open(dir)
	if err != nil { return false, bloggerPublishState{}, err }
	err = directory.Sync()
	closeErr := directory.Close()
	if err != nil || closeErr != nil { return false, bloggerPublishState{}, errors.New("publisher state directory sync failed") }
	return true, state, nil
}

func replaceBloggerPublishState(path string, state bloggerPublishState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".publish-state-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = dir.Sync()
	closeErr := dir.Close()
	if err != nil {
		return err
	}
	return closeErr
}
