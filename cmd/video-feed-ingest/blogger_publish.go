package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	bloggerPublishPath         = "/v1/publish"
	maxBloggerPublishBodyBytes = 128 << 10
	maxBloggerCustomMetadata   = 32 << 10
	bloggerPublishOperationTTL = 4 * time.Hour
)

var bloggerPublishKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

type bloggerPublishRequest struct {
	AccessToken    string   `json:"access_token"`
	BlogID         string   `json:"blog_id"`
	IdempotencyKey string   `json:"idempotency_key"`
	Title          string   `json:"title"`
	Content        string   `json:"content"`
	Labels         []string `json:"labels"`
	Draft          bool     `json:"draft"`
	CustomMetadata string   `json:"custom_metadata,omitempty"`
	SourcePostID   string   `json:"source_post_id,omitempty"`
}

type bloggerPublishPost struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Title string `json:"title"`
	Blog  struct {
		ID string `json:"id"`
	} `json:"blog"`
	CustomMetadata string `json:"customMetaData"`
	Status         string `json:"status"`
	Published      string `json:"published"`
	Content        string `json:"content"`
}

type bloggerPublishList struct {
	Items         []bloggerPublishPost `json:"items"`
	NextPageToken string               `json:"nextPageToken"`
}

type bloggerPublishResult struct {
	ID            string `json:"id"`
	URL           string `json:"url,omitempty"`
	Title         string `json:"title"`
	Draft         bool   `json:"draft"`
	Published     bool   `json:"published"`
	PublishStatus string `json:"publishStatus"`
	Duplicate     bool   `json:"duplicate,omitempty"`
}

func normalizeBloggerCustomMetadata(raw, operationKey string) (string, error) {
	metadata := map[string]json.RawMessage{}
	if strings.TrimSpace(raw) != "" {
		if len(raw) > maxBloggerCustomMetadata || json.Unmarshal([]byte(raw), &metadata) != nil || metadata == nil {
			return "", errors.New("invalid Blogger custom metadata")
		}
	}
	if existing, ok := metadata["blueskiPublishKey"]; ok {
		var key string
		if json.Unmarshal(existing, &key) != nil || key != operationKey {
			return "", errors.New("Blogger metadata contains a different publishing key")
		}
	}
	keyJSON, _ := json.Marshal(operationKey)
	publisherJSON, _ := json.Marshal("blueski-hybrid-v1")
	metadata["blueskiPublishKey"] = keyJSON
	metadata["blueskiPublisher"] = publisherJSON
	encoded, err := json.Marshal(metadata)
	if err != nil || len(encoded) > maxBloggerCustomMetadata {
		return "", errors.New("Blogger custom metadata exceeds its limit")
	}
	return string(encoded), nil
}

func (s *Server) bloggerPublishRequest(ctx context.Context, method, path, accessToken string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "https://www.googleapis.com/blogger/v3"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return s.client.Do(req)
}

func (s *Server) findBloggerPublishDuplicate(ctx context.Context, input bloggerPublishRequest, metadataKey string) (*bloggerPublishPost, error) {
	pageToken := ""
	var duplicate *bloggerPublishPost
	for page := 0; page < 100; page++ {
		query := url.Values{}
		query.Set("maxResults", "100")
		query.Set("fetchBodies", "false")
		query.Add("status", "LIVE")
		query.Add("status", "DRAFT")
		query.Add("status", "SCHEDULED")
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		path := "/blogs/" + url.PathEscape(input.BlogID) + "/posts?" + query.Encode()
		response, err := s.bloggerPublishRequest(ctx, http.MethodGet, path, input.AccessToken, nil)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
		response.Body.Close()
		if readErr != nil || len(body) > 1<<20 {
			return nil, errors.New("Blogger duplicate preflight response was unreadable or oversized")
		}
		if response.StatusCode == http.StatusTooManyRequests {
			return nil, errors.New("blogger_rate_limited")
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return nil, errors.New("Blogger duplicate preflight failed with HTTP " + strconv.Itoa(response.StatusCode))
		}
		var payload bloggerPublishList
		if json.Unmarshal(body, &payload) != nil {
			return nil, errors.New("Blogger duplicate preflight returned invalid JSON")
		}
		for _, post := range payload.Items {
			if post.ID == "" || (post.Blog.ID != "" && post.Blog.ID != input.BlogID) {
				continue
			}
			var metadata map[string]json.RawMessage
			if json.Unmarshal([]byte(post.CustomMetadata), &metadata) != nil {
				continue
			}
			var foundKey string
			if json.Unmarshal(metadata["blueskiPublishKey"], &foundKey) == nil && foundKey == metadataKey {
				if duplicate != nil && duplicate.ID != post.ID {
					return nil, errors.New("Blogger contains multiple posts with this Blueski operation key; manual reconciliation is required")
				}
				copy := post
				duplicate = &copy
			}
		}
		pageToken = payload.NextPageToken
		if pageToken == "" {
			return duplicate, nil
		}
	}
	return nil, errors.New("Blogger duplicate preflight exceeded its 10,000-post safety bound")
}

func (s *Server) updateAndMaybePublishBloggerDraft(ctx context.Context, input bloggerPublishRequest, customMetadata string) (*bloggerPublishPost, int, string) {
	detailPath := "/blogs/" + url.PathEscape(input.BlogID) + "/posts/" + url.PathEscape(input.SourcePostID)
	detail, err := s.bloggerPublishRequest(ctx, http.MethodGet, detailPath, input.AccessToken, nil)
	if err != nil {
		return nil, http.StatusBadGateway, "unknown"
	}
	detailBody, readErr := io.ReadAll(io.LimitReader(detail.Body, 1<<20+1))
	detail.Body.Close()
	if readErr != nil || len(detailBody) > 1<<20 {
		return nil, http.StatusBadGateway, "unknown"
	}
	if detail.StatusCode == http.StatusTooManyRequests {
		return nil, http.StatusTooManyRequests, "failed"
	}
	if detail.StatusCode == http.StatusNotFound {
		return nil, http.StatusNotFound, "failed"
	}
	if detail.StatusCode < 200 || detail.StatusCode >= 300 {
		return nil, http.StatusBadGateway, "unknown"
	}
	var existing bloggerPublishPost
	if json.Unmarshal(detailBody, &existing) != nil || existing.ID != input.SourcePostID ||
		(existing.Blog.ID != "" && existing.Blog.ID != input.BlogID) {
		return nil, http.StatusConflict, "failed"
	}
	alreadyPublished := strings.EqualFold(existing.Status, "LIVE") || existing.Published != ""
	if existing.Status != "" && !strings.EqualFold(existing.Status, "DRAFT") && !alreadyPublished {
		return nil, http.StatusConflict, "failed"
	}
	patchBody, err := json.Marshal(map[string]any{
		"id":             input.SourcePostID,
		"blog":           map[string]string{"id": input.BlogID},
		"title":          strings.TrimSpace(input.Title),
		"content":        input.Content,
		"labels":         input.Labels,
		"customMetaData": customMetadata,
	})
	if err != nil {
		return nil, http.StatusBadRequest, "failed"
	}
	patched, err := s.bloggerPublishRequest(ctx, http.MethodPatch, detailPath, input.AccessToken, patchBody)
	if err != nil {
		return nil, http.StatusBadGateway, "unknown"
	}
	patchedBody, readErr := io.ReadAll(io.LimitReader(patched.Body, 1<<20+1))
	patched.Body.Close()
	if readErr != nil || len(patchedBody) > 1<<20 {
		return nil, http.StatusBadGateway, "unknown"
	}
	if patched.StatusCode == http.StatusTooManyRequests {
		return nil, http.StatusTooManyRequests, "failed"
	}
	if patched.StatusCode < 200 || patched.StatusCode >= 300 {
		status := patched.StatusCode
		if status >= 500 || status == http.StatusRequestTimeout {
			return nil, http.StatusBadGateway, "unknown"
		}
		return nil, status, "failed"
	}
	var post bloggerPublishPost
	if json.Unmarshal(patchedBody, &post) != nil || post.ID != input.SourcePostID ||
		(post.Blog.ID != "" && post.Blog.ID != input.BlogID) {
		return nil, http.StatusBadGateway, "unknown"
	}
	if input.Draft || alreadyPublished {
		return &post, http.StatusOK, "succeeded"
	}
	publishPath := detailPath + "/publish"
	published, err := s.bloggerPublishRequest(ctx, http.MethodPost, publishPath, input.AccessToken, nil)
	if err != nil {
		return nil, http.StatusBadGateway, "unknown"
	}
	publishedBody, readErr := io.ReadAll(io.LimitReader(published.Body, 1<<20+1))
	published.Body.Close()
	if readErr != nil || len(publishedBody) > 1<<20 {
		return nil, http.StatusBadGateway, "unknown"
	}
	if published.StatusCode == http.StatusTooManyRequests {
		return nil, http.StatusTooManyRequests, "failed"
	}
	if published.StatusCode < 200 || published.StatusCode >= 300 {
		status := published.StatusCode
		if status >= 500 || status == http.StatusRequestTimeout {
			return nil, http.StatusBadGateway, "unknown"
		}
		return nil, status, "failed"
	}
	if json.Unmarshal(publishedBody, &post) != nil || post.ID != input.SourcePostID ||
		(post.Blog.ID != "" && post.Blog.ID != input.BlogID) || post.URL == "" {
		return nil, http.StatusBadGateway, "unknown"
	}
	return &post, http.StatusOK, "succeeded"
}

func (s *Server) handleBloggerPublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != bloggerPublishPath {
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
		return
	}
	if !s.cfg.BloggerPublishRelayEnabled || s.cfg.BloggerPublishAccessClientID == "" || s.cfg.BloggerPublishAccessClientSecret == "" || len(s.cfg.BloggerPublishHMACSecret) < 32 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"publishStatus": "failed", "route": "hybrid", "failureStage": "relay", "error": "dedicated Blogger publish relay credentials are not configured"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBloggerPublishBodyBytes+1))
	if err != nil || len(body) > maxBloggerPublishBodyBytes {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !s.authenticateBloggerPublish(r, body, time.Now()) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	select {
	case s.publishSem <- struct{}{}:
		defer func() { <-s.publishSem }()
	default:
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"publishStatus": "failed", "route": "hybrid", "failureStage": "relay", "error": "Blogger publish relay is at bounded concurrency capacity"})
		return
	}
	var input bloggerPublishRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		!blogIDPattern.MatchString(input.BlogID) || (input.SourcePostID != "" && !blogIDPattern.MatchString(input.SourcePostID)) || !bloggerPublishKeyPattern.MatchString(input.IdempotencyKey) ||
		len(input.AccessToken) < 20 || len(input.AccessToken) > 4096 ||
		strings.TrimSpace(input.Title) == "" || len(input.Title) > 300 ||
		strings.TrimSpace(input.Content) == "" || len(input.Content) > 100000 ||
		len(input.Labels) > 20 {
		http.Error(w, "invalid Blogger publish request", http.StatusBadRequest)
		return
	}
	for _, label := range input.Labels {
		if strings.TrimSpace(label) == "" || len(label) > 100 {
			http.Error(w, "invalid Blogger labels", http.StatusBadRequest)
			return
		}
	}
	customMetadata, err := normalizeBloggerCustomMetadata(input.CustomMetadata, input.IdempotencyKey)
	if err != nil {
		http.Error(w, "invalid Blogger metadata", http.StatusBadRequest)
		return
	}

	// Serialize this worker's publish attempts. The canonical operation key is
	// also written into Blogger metadata so a restart or an ambiguous response
	// can be reconciled by either route without blindly inserting again.
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 11*time.Second)
	defer cancel()
	duplicate, err := s.findBloggerPublishDuplicate(ctx, input, input.IdempotencyKey)
	if err != nil {
		if err.Error() == "blogger_rate_limited" {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"publishStatus": "failed", "retryable": true, "failureStage": "provider", "error": "Blogger is rate limited; no new post was inserted"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"publishStatus": "unknown", "error": "Blogger duplicate preflight could not be completed; no new post was inserted"})
		return
	}
	if duplicate != nil {
		if input.SourcePostID != "" && duplicate.ID != input.SourcePostID {
			writeJSON(w, http.StatusConflict, map[string]any{"publishStatus": "failed", "failureStage": "validation", "error": "the shared operation key belongs to a different Blogger post"})
			return
		}
		if input.SourcePostID != "" && !input.Draft {
			post, status, publishStatus := s.updateAndMaybePublishBloggerDraft(ctx, input, customMetadata)
			if post == nil {
				writeJSON(w, status, map[string]any{"publishStatus": publishStatus, "failureStage": "provider", "error": "Blogger media draft could not be safely finalized"})
				return
			}
			writeJSON(w, http.StatusOK, bloggerPublishResult{ID: post.ID, URL: post.URL, Title: post.Title, Draft: false, Published: true, PublishStatus: "succeeded", Duplicate: true})
			return
		}
		writeJSON(w, http.StatusOK, bloggerPublishResult{ID: duplicate.ID, URL: duplicate.URL, Title: duplicate.Title, Draft: input.Draft, Published: !input.Draft, PublishStatus: "succeeded", Duplicate: true})
		return
	}
	if input.SourcePostID != "" {
		post, status, publishStatus := s.updateAndMaybePublishBloggerDraft(ctx, input, customMetadata)
		if post == nil {
			writeJSON(w, status, map[string]any{"publishStatus": publishStatus, "failureStage": "provider", "error": "Blogger media draft could not be safely updated or published"})
			return
		}
		writeJSON(w, http.StatusOK, bloggerPublishResult{ID: post.ID, URL: post.URL, Title: post.Title, Draft: input.Draft, Published: !input.Draft, PublishStatus: "succeeded"})
		return
	}

	labels := append([]string{}, input.Labels...)
	postBody := map[string]any{
		"kind":           "blogger#post",
		"blog":           map[string]string{"id": input.BlogID},
		"title":          strings.TrimSpace(input.Title),
		"content":        input.Content,
		"labels":         labels,
		"customMetaData": customMetadata,
	}
	encoded, err := json.Marshal(postBody)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"publishStatus": "failed", "error": "Invalid Blogger post payload"})
		return
	}
	path := "/blogs/" + url.PathEscape(input.BlogID) + "/posts"
	if input.Draft {
		path += "?isDraft=true"
	}
	response, err := s.bloggerPublishRequest(ctx, http.MethodPost, path, input.AccessToken, encoded)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"publishStatus": "unknown", "error": "Blogger publication outcome is unknown; reconcile the same operation key"})
		return
	}
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	response.Body.Close()
	if readErr != nil || len(responseBody) > 1<<20 {
		writeJSON(w, http.StatusBadGateway, map[string]any{"publishStatus": "unknown", "error": "Blogger response could not be safely read; reconcile the same operation key"})
		return
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		status := response.StatusCode
		publishStatus := "failed"
		if status == http.StatusRequestTimeout || status >= 500 {
			publishStatus = "unknown"
		}
		writeJSON(w, status, map[string]any{"publishStatus": publishStatus, "retryable": status == http.StatusTooManyRequests, "failureStage": "provider", "upstreamStatus": status, "error": "Blogger rejected or did not confirm the publishing request"})
		return
	}
	var post bloggerPublishPost
	if json.Unmarshal(responseBody, &post) != nil || post.ID == "" ||
		(!input.Draft && post.URL == "") || (post.Blog.ID != "" && post.Blog.ID != input.BlogID) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"publishStatus": "unknown", "error": "Blogger returned an incomplete post identity; reconcile the same operation key"})
		return
	}
	writeJSON(w, http.StatusOK, bloggerPublishResult{ID: post.ID, URL: post.URL, Title: post.Title, Draft: input.Draft, Published: !input.Draft, PublishStatus: "succeeded"})
}
