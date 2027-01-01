package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	federationrelay "github.com/Trendyzima/Testagram-backend-/internal/federationrelay"
)

const (
	maxRequestBytes = 16 << 10
	maxFeedBytes    = 2 << 20
	maxManifest     = 256 << 10
	maxCandidates   = 20
	maxJobTTL       = 4 * time.Hour
	signatureSkew   = 5 * time.Minute
)

var (
	jobIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{16,96}$`)
	blogIDPattern = regexp.MustCompile(`^[0-9]{5,30}$`)
	postIDPattern = regexp.MustCompile(`blog-([0-9]{5,30})\.post-([0-9]{5,30})`)
	videoPattern  = regexp.MustCompile(`(?i)BLOG_video_class|b-hbp-video|/video\.g\?token=|blogger\.googleusercontent\.com/.+\.(mp4|m4v|webm|ogv?)(?:[?#"' ]|$)`)
)

type Config struct {
	ListenAddr                       string
	SpoolDir                         string
	SpoolMaxBytes                    int64
	SpoolMaxFiles                    int
	AccessClientID                   string
	AccessClientSecret               string
	HMACSecret                       []byte
	BloggerPublishRelayEnabled       bool
	BloggerPublishAccessClientID     string
	BloggerPublishAccessClientSecret string
	BloggerPublishHMACSecret         []byte
	FeedBaseURL                      string

	FederationRelayEnabled            bool
	FederationRelaySpoolDir           string
	FederationRelayHMACSecret         []byte
	FederationRelayAccessClientID     string
	FederationRelayAccessClientSecret string
	FederationRelayMainURL            string
}

type Candidate struct {
	PostID      string `json:"post_id"`
	PostURL     string `json:"post_url"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Published   string `json:"published,omitempty"`
	Updated     string `json:"updated,omitempty"`
	HasVideo    bool   `json:"has_video"`
	ContentHash string `json:"content_hash"`
}

type Manifest struct {
	JobID        string      `json:"job_id"`
	BlogID       string      `json:"blog_id"`
	CreatedAt    time.Time   `json:"created_at"`
	ExpiresAt    time.Time   `json:"expires_at"`
	ETag         string      `json:"etag,omitempty"`
	LastModified string      `json:"last_modified,omitempty"`
	Candidates   []Candidate `json:"candidates"`
}

type jobRequest struct {
	JobID        string `json:"job_id"`
	BlogID       string `json:"blog_id"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
}

type atomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID        string `xml:"id"`
	Title     string `xml:"title"`
	Updated   string `xml:"updated"`
	Published string `xml:"published"`
	Author    struct {
		Name string `xml:"name"`
	} `xml:"author"`
	Links   []atomLink `xml:"link"`
	Content string     `xml:",innerxml"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

type Spool struct {
	dir      string
	maxBytes int64
	maxFiles int
	mu       sync.Mutex
}

func NewSpool(dir string, maxBytes int64, maxFiles int) (*Spool, error) {
	if strings.TrimSpace(dir) == "" || maxBytes < maxManifest || maxFiles < 1 {
		return nil, errors.New("invalid spool configuration")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	s := &Spool{dir: dir, maxBytes: maxBytes, maxFiles: maxFiles}
	if err := s.Cleanup(time.Now()); err != nil {
		return nil, err
	}
	return s, nil
}

func safeJobID(id string) bool { return jobIDPattern.MatchString(id) }

func (s *Spool) path(id string) string { return filepath.Join(s.dir, id+".json") }

func (s *Spool) Cleanup(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if entry.Name() == ".auth-nonces" {
				continue
			}
			return fmt.Errorf("unexpected directory in spool")
		}
		name := entry.Name()
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular spool entry")
		}
		if strings.HasPrefix(name, ".manifest-") && strings.HasSuffix(name, ".tmp") {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
				return err
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			return fmt.Errorf("unexpected file in spool")
		}
		id := strings.TrimSuffix(name, ".json")
		if !safeJobID(id) {
			return fmt.Errorf("unexpected spool filename")
		}
		path := s.path(id)
		if info.Size() > maxManifest {
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var manifest Manifest
		if json.Unmarshal(raw, &manifest) != nil || manifest.JobID != id || manifest.ExpiresAt.IsZero() {
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if !manifest.ExpiresAt.After(now) {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// Usage returns a bounded snapshot of the metadata-only spool. It deliberately
// exposes no filenames, job IDs, blog IDs, manifest contents or filesystem paths.
func (s *Spool) Usage() (bytes int64, files int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, 0, err
	}
	for _, entry := range entries {
		info, statErr := entry.Info()
		if statErr != nil {
			return 0, 0, statErr
		}
		if entry.IsDir() && entry.Name() == ".auth-nonces" {
			continue
		}
		if !info.Mode().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") ||
			!safeJobID(strings.TrimSuffix(entry.Name(), ".json")) || info.Size() > maxManifest {
			return 0, 0, errors.New("spool contains an invalid entry")
		}
		bytes += info.Size()
		files++
	}
	return bytes, files, nil
}

func (s *Spool) Get(id string, now time.Time) (*Manifest, error) {
	if !safeJobID(id) {
		return nil, errors.New("invalid job id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	info, statErr := os.Stat(s.path(id))
	if errors.Is(statErr, os.ErrNotExist) {
		return nil, nil
	}
	if statErr != nil {
		return nil, statErr
	}
	if !info.Mode().IsRegular() || info.Size() > maxManifest {
		return nil, errors.New("invalid spool manifest")
	}
	raw, err := os.ReadFile(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m.JobID != id || !m.ExpiresAt.After(now) {
		_ = os.Remove(s.path(id))
		return nil, nil
	}
	return &m, nil
}

func (s *Spool) Delete(id string) error {
	if !safeJobID(id) {
		return errors.New("invalid job id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Spool) Put(m Manifest, now time.Time) error {
	if !safeJobID(m.JobID) || !blogIDPattern.MatchString(m.BlogID) {
		return errors.New("invalid spool identity")
	}
	if !m.ExpiresAt.After(now) || m.ExpiresAt.After(m.CreatedAt.Add(maxJobTTL)) {
		return errors.New("invalid manifest expiry")
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(raw) > maxManifest || int64(len(raw)) > s.maxBytes {
		return errors.New("manifest exceeds spool byte limit")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var used int64
	var count int
	for _, entry := range entries {
		if entry.IsDir() {
			if entry.Name() == ".auth-nonces" {
				continue
			}
			return errors.New("unexpected spool directory")
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".manifest-") && strings.HasSuffix(name, ".tmp") {
			return errors.New("stale temporary spool entry; cleanup required")
		}
		if !strings.HasSuffix(name, ".json") {
			return errors.New("unexpected spool file")
		}
		id := strings.TrimSuffix(name, ".json")
		if !safeJobID(id) {
			return errors.New("unexpected spool filename")
		}
		if id == m.JobID {
			return errors.New("job already exists")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > maxManifest {
			return errors.New("invalid spool entry type or size")
		}
		existingRaw, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			return err
		}
		var existing Manifest
		if err := json.Unmarshal(existingRaw, &existing); err != nil || existing.JobID != id || existing.CreatedAt.IsZero() {
			return errors.New("invalid stored manifest; cleanup required")
		}
		if !existing.ExpiresAt.After(now) {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
				return err
			}
			continue
		}
		used += info.Size()
		count++
	}

	// Never evict an unexpired manifest: Main may be relying on this
	// staged job until it has durably accepted the manifest. Quota pressure
	// therefore applies backpressure and leaves all accepted work intact.
	if count >= s.maxFiles || used+int64(len(raw)) > s.maxBytes {
		return errors.New("spool quota exceeded; admission paused")
	}

	tmp, err := os.CreateTemp(s.dir, ".manifest-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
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
	if err := os.Link(tmpName, s.path(m.JobID)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errors.New("job already exists")
		}
		return err
	}
	return nil
}

type publishKeyLock struct {
	mu   sync.Mutex
	refs int
}

type Server struct {
	cfg             Config
	spool           *Spool
	client          *http.Client
	fetchBase       string
	sem             chan struct{}
	publishSem      chan struct{}
	nonceStore      *nonceStore
	jobMu           sync.Mutex
	publishLocksMu  sync.Mutex
	publishLocks    map[string]*publishKeyLock
	rateMu          sync.Mutex
	blogFetch       map[string]time.Time
	windowAt        time.Time
	windowN         int

	relayHandler http.Handler
	relayWorker  *federationrelay.Worker
	relaySpool   *federationrelay.Spool
}

func (s *Server) lockPublishOperation(key string) func() {
	s.publishLocksMu.Lock()
	if s.publishLocks == nil {
		s.publishLocks = make(map[string]*publishKeyLock)
	}
	lock := s.publishLocks[key]
	if lock == nil {
		lock = &publishKeyLock{}
		s.publishLocks[key] = lock
	}
	lock.refs++
	s.publishLocksMu.Unlock()

	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.publishLocksMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(s.publishLocks, key)
		}
		s.publishLocksMu.Unlock()
	}
}

func NewServer(cfg Config) (*Server, error) {
	if cfg.AccessClientID == "" || len(cfg.AccessClientSecret) < 20 || len(cfg.HMACSecret) < 32 {
		return nil, errors.New("video ingest requires HMAC and dedicated Cloudflare Access credentials")
	}
	if cfg.BloggerPublishRelayEnabled {
		if cfg.BloggerPublishAccessClientID == "" || len(cfg.BloggerPublishAccessClientSecret) < 20 || len(cfg.BloggerPublishHMACSecret) < 32 {
			return nil, errors.New("Blogger publish relay requires its own HMAC key and dedicated Cloudflare Access credentials")
		}
		if subtle.ConstantTimeCompare([]byte(cfg.BloggerPublishAccessClientID), []byte(cfg.AccessClientID)) == 1 ||
			subtle.ConstantTimeCompare([]byte(cfg.BloggerPublishAccessClientSecret), []byte(cfg.AccessClientSecret)) == 1 {
			return nil, errors.New("Blogger publish Access credentials must be distinct from video-ingest credentials")
		}
		if hmac.Equal(cfg.BloggerPublishHMACSecret, cfg.HMACSecret) {
			return nil, errors.New("Blogger publish HMAC key must be distinct from video-ingest HMAC key")
		}
		if cfg.FederationRelayEnabled {
			if subtle.ConstantTimeCompare([]byte(cfg.BloggerPublishAccessClientID), []byte(cfg.FederationRelayAccessClientID)) == 1 ||
				subtle.ConstantTimeCompare([]byte(cfg.BloggerPublishAccessClientSecret), []byte(cfg.FederationRelayAccessClientSecret)) == 1 {
				return nil, errors.New("Blogger publish Access credentials must be distinct from Federation relay credentials")
			}
			if hmac.Equal(cfg.BloggerPublishHMACSecret, cfg.FederationRelayHMACSecret) {
				return nil, errors.New("Blogger publish HMAC key must be distinct from Federation relay HMAC key")
			}
		}
	}
	if cfg.FeedBaseURL == "" {
		cfg.FeedBaseURL = "https://www.blogger.com/feeds"
	}
	base, err := url.Parse(cfg.FeedBaseURL)
	if err != nil || base.Scheme != "https" || base.Host != "www.blogger.com" || base.Path != "/feeds" {
		return nil, errors.New("feed base URL must be the fixed Blogger HTTPS feed origin")
	}
	spool, err := NewSpool(cfg.SpoolDir, cfg.SpoolMaxBytes, cfg.SpoolMaxFiles)
	if err != nil {
		return nil, err
	}
	nonceStore, err := newNonceStore(filepath.Join(cfg.SpoolDir, ".auth-nonces"))
	if err != nil {
		return nil, fmt.Errorf("initialize durable video-ingest replay protection: %w", err)
	}
	server := &Server{
		cfg: cfg, spool: spool, fetchBase: strings.TrimRight(cfg.FeedBaseURL, "/"), nonceStore: nonceStore,
		client: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
		sem: make(chan struct{}, 1), publishSem: make(chan struct{}, 4), publishLocks: make(map[string]*publishKeyLock), blogFetch: make(map[string]time.Time),
	}
	if cfg.FederationRelayEnabled {
		if len(cfg.FederationRelayHMACSecret) < 32 ||
			cfg.FederationRelayAccessClientID == "" || cfg.FederationRelayAccessClientSecret == "" {
			return nil, errors.New("optional Federation relay requires its own HMAC key and dedicated Access credentials")
		}
		if subtle.ConstantTimeCompare([]byte(cfg.FederationRelayAccessClientID), []byte(cfg.AccessClientID)) == 1 ||
			subtle.ConstantTimeCompare([]byte(cfg.FederationRelayAccessClientSecret), []byte(cfg.AccessClientSecret)) == 1 {
			return nil, errors.New("Federation relay Access credentials must be distinct from video-ingest credentials")
		}
		if hmac.Equal(cfg.HMACSecret, cfg.FederationRelayHMACSecret) {
			return nil, errors.New("Federation relay HMAC key must be distinct from video-ingest HMAC key")
		}
		relaySpool, err := federationrelay.NewSpool(cfg.FederationRelaySpoolDir, federationrelay.MaxSpoolBytes, federationrelay.MaxRecords)
		if err != nil {
			return nil, fmt.Errorf("initialize optional Federation relay spool: %w", err)
		}
		auth := &federationrelay.Authenticator{
			HMACKey: cfg.FederationRelayHMACSecret, AccessClientID: cfg.FederationRelayAccessClientID,
			AccessClientSecret: cfg.FederationRelayAccessClientSecret,
		}
		relayServer, err := federationrelay.NewServer(relaySpool, auth)
		if err != nil {
			return nil, err
		}
		mainClient, err := federationrelay.NewHTTPMainClient(cfg.FederationRelayMainURL, auth)
		if err != nil {
			return nil, err
		}
		worker, err := federationrelay.NewWorker(relaySpool, mainClient, federationrelay.NewHTTPDeliverer())
		if err != nil {
			return nil, err
		}
		server.relaySpool = relaySpool
		server.relayHandler = relayServer.Handler()
		server.relayWorker = worker
	}
	return server, nil
}

func videoIngestRequestSignature(secret []byte, method, path, timestamp, nonce string, body []byte) string {
	bodyDigest := sha256.Sum256(body)
	canonical := strings.Join([]string{strings.ToUpper(method), path, timestamp, nonce, hex.EncodeToString(bodyDigest[:])}, "\n")
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(canonical))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) authenticate(r *http.Request, body []byte, now time.Time) bool {
	return s.authenticateWithCredentials(r, body, now, s.cfg.AccessClientID, s.cfg.AccessClientSecret, s.cfg.HMACSecret)
}

func (s *Server) authenticateBloggerPublish(r *http.Request, body []byte, now time.Time) bool {
	return s.authenticateWithCredentials(r, body, now, s.cfg.BloggerPublishAccessClientID, s.cfg.BloggerPublishAccessClientSecret, s.cfg.BloggerPublishHMACSecret)
}

func (s *Server) authenticateWithCredentials(r *http.Request, body []byte, now time.Time, accessClientID, accessClientSecret string, hmacSecret []byte) bool {
	if len(hmacSecret) < 32 || accessClientID == "" || accessClientSecret == "" {
		return false
	}
	clientID := r.Header.Get("CF-Access-Client-Id")
	clientSecret := r.Header.Get("CF-Access-Client-Secret")
	if subtle.ConstantTimeCompare([]byte(clientID), []byte(accessClientID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(clientSecret), []byte(accessClientSecret)) != 1 {
		return false
	}
	ts := r.Header.Get("X-Testagram-Timestamp")
	nonce := r.Header.Get("X-Testagram-Nonce")
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(nonce) < 16 || len(nonce) > 128 {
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
	expected := videoIngestRequestSignature(hmacSecret, r.Method, r.URL.Path, ts, nonce, body)
	if !hmac.Equal([]byte(provided), []byte(expected)) {
		return false
	}
	if s.nonceStore == nil {
		return false
	}
	return s.nonceStore.consume(nonce, requestTime.Add(signatureSkew), now)
}

func (s *Server) allowFetch(blogID string, now time.Time) bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.windowAt.IsZero() || now.Sub(s.windowAt) >= time.Hour {
		s.windowAt = now
		s.windowN = 0
	}
	if s.windowN >= 12 {
		return false
	}
	if last, ok := s.blogFetch[blogID]; ok && now.Sub(last) < 15*time.Minute {
		return false
	}
	s.blogFetch[blogID] = now
	s.windowN++
	for id, at := range s.blogFetch {
		if now.Sub(at) >= time.Hour {
			delete(s.blogFetch, id)
		}
	}
	return true
}

func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/jobs" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil || len(body) > maxRequestBytes {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	now := time.Now()
	if !s.authenticate(r, body, now) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var input jobRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil || !safeJobID(input.JobID) || !blogIDPattern.MatchString(input.BlogID) ||
		len(input.ETag) > 256 || strings.ContainsAny(input.ETag, "\r\n") ||
		len(input.LastModified) > 128 || (input.LastModified != "" && func() bool { _, err := http.ParseTime(input.LastModified); return err != nil }()) {
		http.Error(w, "invalid job", http.StatusBadRequest)
		return
	}
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if err := s.spool.Cleanup(now); err != nil {
		http.Error(w, "spool unavailable", http.StatusServiceUnavailable)
		return
	}
	if cached, err := s.spool.Get(input.JobID, now); err != nil {
		http.Error(w, "spool unavailable", http.StatusServiceUnavailable)
		return
	} else if cached != nil {
		writeJSON(w, http.StatusOK, cached)
		return
	}
	// Admission pressure is evaluated only after the cached-manifest lookup.
	// This lets Main retrieve and acknowledge already accepted work while
	// preventing new optional Blogger scans from increasing spool pressure.
	usedBytes, usedFiles, usageErr := s.spool.Usage()
	if usageErr != nil {
		http.Error(w, "spool unavailable", http.StatusServiceUnavailable)
		return
	}
	if spoolPressure(usedBytes, usedFiles, s.cfg.SpoolMaxBytes, s.cfg.SpoolMaxFiles) != "normal" {
		w.Header().Set("Retry-After", "300")
		http.Error(w, "spool pressure: new admission paused; accepted manifests remain drainable", http.StatusTooManyRequests)
		return
	}
	if !s.allowFetch(input.BlogID, now) {
		http.Error(w, "Blogger feed rate limit reached", http.StatusTooManyRequests)
		return
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		http.Error(w, "ingestion busy", http.StatusTooManyRequests)
		return
	}
	candidates, etag, lastModified, err := s.fetchBloggerCandidates(r.Context(), input.BlogID, input.ETag, input.LastModified)
	if err != nil {
		http.Error(w, "Blogger feed temporarily unavailable", http.StatusBadGateway)
		return
	}
	if len(candidates) > maxCandidates {
		candidates = candidates[:maxCandidates]
	}
	manifest := Manifest{JobID: input.JobID, BlogID: input.BlogID, CreatedAt: now.UTC(), ExpiresAt: now.Add(maxJobTTL).UTC(), ETag: etag, LastModified: lastModified, Candidates: candidates}
	if err := s.spool.Put(manifest, now); err != nil {
		if strings.Contains(err.Error(), "quota") {
			http.Error(w, "spool quota reached", http.StatusInsufficientStorage)
			return
		}
		http.Error(w, "spool write failed", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, manifest)
}

func (s *Server) handleJobDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/jobs/")
	if strings.Contains(id, "/") || !safeJobID(id) {
		http.Error(w, "invalid job id", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1))
	if err != nil || len(body) != 0 {
		http.Error(w, "delete body must be empty", http.StatusBadRequest)
		return
	}
	if !s.authenticate(r, body, time.Now()) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := s.spool.Delete(id); err != nil {
		http.Error(w, "spool delete failed", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) fetchBloggerCandidates(ctx context.Context, blogID, etag, lastModified string) ([]Candidate, string, string, error) {
	if !blogIDPattern.MatchString(blogID) {
		return nil, "", "", errors.New("invalid Blogger blog id")
	}
	feedURL := s.fetchBase + "/" + blogID + "/posts/default?alt=atom&max-results=100"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("Accept", "application/atom+xml, application/xml;q=0.9")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		newETag := resp.Header.Get("ETag")
		if newETag == "" {
			newETag = etag
		}
		newLastModified := resp.Header.Get("Last-Modified")
		if newLastModified == "" {
			newLastModified = lastModified
		}
		return []Candidate{}, newETag, newLastModified, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", "", fmt.Errorf("Blogger returned status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxFeedBytes {
		return nil, "", "", errors.New("Blogger feed too large")
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "xml") && !strings.Contains(contentType, "atom") {
		return nil, "", "", errors.New("Blogger feed is not XML")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil || len(raw) > maxFeedBytes {
		return nil, "", "", errors.New("Blogger feed exceeds limit")
	}
	var feed atomFeed
	if err := xml.Unmarshal(raw, &feed); err != nil {
		return nil, "", "", err
	}
	out := make([]Candidate, 0, len(feed.Entries))
	for _, entry := range feed.Entries {
		match := postIDPattern.FindStringSubmatch(entry.ID)
		if len(match) != 3 || match[1] != blogID {
			continue
		}
		postURL := ""
		for _, link := range entry.Links {
			if link.Rel == "alternate" && link.Href != "" {
				u, err := url.Parse(link.Href)
				if err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" &&
					u.Hostname() != "" && u.Hostname() != "localhost" && !strings.HasSuffix(u.Hostname(), ".localhost") {
					postURL = u.String()
					break
				}
			}
		}
		if postURL == "" {
			continue
		}
		content := html.UnescapeString(entry.Content)
		if !videoPattern.MatchString(content) {
			continue
		}
		hash := sha256.Sum256([]byte(content))
		out = append(out, Candidate{
			PostID: match[2], PostURL: postURL, Title: truncate(entry.Title, 300),
			Author: truncate(entry.Author.Name, 120), Published: entry.Published, Updated: entry.Updated,
			HasVideo: videoPattern.MatchString(content), ContentHash: hex.EncodeToString(hash[:]),
		})
		if len(out) >= maxCandidates {
			break
		}
	}
	return out, safeETag(resp.Header.Get("ETag")), safeLastModified(resp.Header.Get("Last-Modified")), nil
}

func safeETag(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 256 || strings.ContainsAny(value, "\r\n") {
		return ""
	}
	return value
}

func safeLastModified(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 128 || strings.ContainsAny(value, "\r\n") {
		return ""
	}
	if value != "" {
		if _, err := http.ParseTime(value); err != nil {
			return ""
		}
	}
	return value
}

func truncate(value string, limit int) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// spoolPressure returns the highest pressure tier across byte and file quotas.
// Thresholds are inclusive; admission pauses at 70%, before hard capacity.
func spoolPressure(usedBytes int64, usedFiles int, maxBytes int64, maxFiles int) string {
	if maxBytes <= 0 || maxFiles <= 0 || usedBytes < 0 || usedFiles < 0 {
		return "critical"
	}
	byteRatio := float64(usedBytes) / float64(maxBytes)
	fileRatio := float64(usedFiles) / float64(maxFiles)
	ratio := byteRatio
	if fileRatio > ratio {
		ratio = fileRatio
	}
	switch {
	case ratio >= 0.90:
		return "critical"
	case ratio >= 0.80:
		return "high"
	case ratio >= 0.70:
		return "elevated"
	default:
		return "normal"
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "metadata-ingest"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := s.spool.Cleanup(time.Now()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ready": false, "role": "metadata-ingest"})
			return
		}
		if s.relaySpool != nil {
			if _, _, err := s.relaySpool.Usage(time.Now()); err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ready": false, "role": "metadata-ingest"})
				return
			}
		}
		usedBytes, usedFiles, err := s.spool.Usage()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ready": false, "role": "metadata-ingest"})
			return
		}
		pressure := spoolPressure(usedBytes, usedFiles, s.cfg.SpoolMaxBytes, s.cfg.SpoolMaxFiles)
		// Readiness means the process can safely drain accepted manifests.
		// Admission is a separate signal so Main never strands accepted work
		// merely because the spool is under pressure.
		writeJSON(w, http.StatusOK, map[string]any{
			"ready": true, "drain_ready": true, "accepting_new_jobs": pressure == "normal",
			"pressure": pressure, "role": "metadata-ingest",
			"spool_bytes": usedBytes, "spool_files": usedFiles,
			"spool_max_bytes": s.cfg.SpoolMaxBytes, "spool_max_files": s.cfg.SpoolMaxFiles,
		})
	})
	mux.HandleFunc("/v1/jobs", s.handleJob)
	mux.HandleFunc("/v1/publish", s.handleBloggerPublish)
	mux.HandleFunc("/v1/jobs/", s.handleJobDelete)
	if s.relayHandler != nil {
		mux.Handle("/v1/relay/", s.relayHandler)
	}
	return mux
}

func envInt(name string, fallback int64) int64 {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func loadOptionalRelaySecret(envName, fileEnv string) ([]byte, error) {
	if path := strings.TrimSpace(os.Getenv(fileEnv)); path != "" {
		value, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", fileEnv, err)
		}
		if len(value) < 32 {
			return nil, fmt.Errorf("%s must contain at least 32 bytes", fileEnv)
		}
		return value, nil
	}
	value := []byte(os.Getenv(envName))
	if len(value) < 32 {
		return nil, fmt.Errorf("%s or %s must provide at least 32 bytes", envName, fileEnv)
	}
	return value, nil
}

func loadOptionalSecretText(envName, fileEnv string) (string, error) {
	if path := strings.TrimSpace(os.Getenv(fileEnv)); path != "" {
		info, err := os.Lstat(path)
		if err != nil {
			return "", fmt.Errorf("stat %s: %w", fileEnv, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s must point to a regular secret file", fileEnv)
		}
		value, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", fileEnv, err)
		}
		text := strings.TrimSpace(string(value))
		if text == "" || len(text) > 4096 {
			return "", fmt.Errorf("%s must contain 1-4096 non-whitespace bytes", fileEnv)
		}
		return text, nil
	}
	text := strings.TrimSpace(os.Getenv(envName))
	if len(text) > 4096 {
		return "", fmt.Errorf("%s exceeds the 4096-byte limit", envName)
	}
	return text, nil
}

func run() error {
	accessClientID, err := loadOptionalSecretText("VIDEO_INGEST_ACCESS_CLIENT_ID", "VIDEO_INGEST_ACCESS_CLIENT_ID_FILE")
	if err != nil {
		return err
	}
	accessClientSecret, err := loadOptionalSecretText("VIDEO_INGEST_ACCESS_CLIENT_SECRET", "VIDEO_INGEST_ACCESS_CLIENT_SECRET_FILE")
	if err != nil {
		return err
	}
	hmacSecret, err := loadOptionalRelaySecret("VIDEO_INGEST_HMAC_KEY", "VIDEO_INGEST_HMAC_KEY_FILE")
	if err != nil {
		return err
	}
	if accessClientID == "" || accessClientSecret == "" || len(hmacSecret) < 32 {
		return errors.New("VIDEO_INGEST_HMAC_KEY and dedicated Access client ID/secret are required")
	}
	relaySetting := strings.ToLower(strings.TrimSpace(os.Getenv("FEDERATION_RELAY_ENABLED")))
	if relaySetting != "" && relaySetting != "true" && relaySetting != "false" {
		return errors.New("FEDERATION_RELAY_ENABLED must be exactly true or false")
	}
	relayEnabled := relaySetting == "true"
	cfg := Config{
		ListenAddr:              env("INGEST_LISTEN_ADDR", "127.0.0.1:8788"),
		SpoolDir:                env("INGEST_SPOOL_DIR", "/data/blueski-video-ingest/spool"),
		SpoolMaxBytes:           envInt("INGEST_SPOOL_MAX_BYTES", 10<<20),
		SpoolMaxFiles:           int(envInt("INGEST_SPOOL_MAX_FILES", 100)),
		AccessClientID:          accessClientID,
		AccessClientSecret:      accessClientSecret,
		HMACSecret:              hmacSecret,
		FederationRelayEnabled:  relayEnabled,
		FederationRelaySpoolDir: env("FEDERATION_RELAY_SPOOL_DIR", "/data/blueski-federation-relay/spool"),
		FederationRelayMainURL:  env("FEDERATION_RELAY_MAIN_URL", "https://api.blueski.top"),
	}
	publishRelaySetting := strings.ToLower(strings.TrimSpace(os.Getenv("BLOGGER_PUBLISH_RELAY_ENABLED")))
	if publishRelaySetting != "" && publishRelaySetting != "true" && publishRelaySetting != "false" {
		return errors.New("BLOGGER_PUBLISH_RELAY_ENABLED must be exactly true or false")
	}
	cfg.BloggerPublishRelayEnabled = publishRelaySetting == "true"
	if cfg.BloggerPublishRelayEnabled {
		cfg.BloggerPublishHMACSecret, err = loadOptionalRelaySecret("BLOGGER_PUBLISH_HMAC_KEY", "BLOGGER_PUBLISH_HMAC_KEY_FILE")
		if err != nil {
			return err
		}
		cfg.BloggerPublishAccessClientID, err = loadOptionalSecretText("BLOGGER_PUBLISH_ACCESS_CLIENT_ID", "BLOGGER_PUBLISH_ACCESS_CLIENT_ID_FILE")
		if err != nil {
			return err
		}
		cfg.BloggerPublishAccessClientSecret, err = loadOptionalSecretText("BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET", "BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET_FILE")
		if err != nil {
			return err
		}
		if cfg.BloggerPublishAccessClientID == "" || cfg.BloggerPublishAccessClientSecret == "" || len(cfg.BloggerPublishHMACSecret) < 32 {
			return errors.New("enabled Blogger publish relay requires its own dedicated Access client ID, Access secret and HMAC key")
		}
	}
	if relayEnabled {
		cfg.FederationRelayHMACSecret, err = loadOptionalRelaySecret("FEDERATION_RELAY_HMAC_KEY", "FEDERATION_RELAY_HMAC_KEY_FILE")
		if err != nil {
			return err
		}
		cfg.FederationRelayAccessClientID, err = loadOptionalSecretText("FEDERATION_RELAY_ACCESS_CLIENT_ID", "FEDERATION_RELAY_ACCESS_CLIENT_ID_FILE")
		if err != nil {
			return err
		}
		cfg.FederationRelayAccessClientSecret, err = loadOptionalSecretText("FEDERATION_RELAY_ACCESS_CLIENT_SECRET", "FEDERATION_RELAY_ACCESS_CLIENT_SECRET_FILE")
		if err != nil {
			return err
		}
		if cfg.FederationRelayAccessClientID == "" || cfg.FederationRelayAccessClientSecret == "" {
			return errors.New("optional Federation relay requires dedicated Access client ID and secret")
		}
	}
	server, err := NewServer(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if server.relayWorker != nil {
		go server.relayWorker.Run(ctx)
	}
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if err := server.spool.Cleanup(now); err != nil {
					log.Printf("spool cleanup failed; admission will fail closed: %v", err)
				}
			}
		}
	}()
	httpServer := &http.Server{Addr: cfg.ListenAddr, Handler: server.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	log.Printf("video feed metadata worker listening on %s", cfg.ListenAddr)
	err = httpServer.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func env(name, fallback string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	return value
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
