package platformclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxResponseBytes = 64 << 10

type Client struct {
	baseURL *url.URL
	token   string
	http    *http.Client
}

type FeatureFlag struct {
	Key     string          `json:"key"`
	Enabled bool            `json:"enabled"`
	Public  bool            `json:"public"`
	Value   json.RawMessage `json:"value"`
}

type Event struct {
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
	EventName   string         `json:"event_name"`
	UserID      *string        `json:"user_id,omitempty"`
	SessionHash string         `json:"session_hash,omitempty"`
	Properties  map[string]any `json:"properties"`
}

type Audit struct {
	ActorID     *string        `json:"actor_id,omitempty"`
	Action      string         `json:"action"`
	ResourceType string        `json:"resource_type"`
	ResourceID  string         `json:"resource_id"`
	Metadata    map[string]any `json:"metadata"`
}

// New creates a client for the private Data Centre platform API. Plain HTTP is
// accepted only for private service names or private/loopback IP addresses.
func New(baseURL, token string, client *http.Client) (*Client, error) {
	baseURL = strings.TrimSpace(baseURL)
	token = strings.TrimSpace(token)
	if baseURL == "" || len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("platform API URL and a 32-character single-token credential are required")
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("platform API URL must be an absolute HTTP(S) origin")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("platform API URL must use HTTP or HTTPS")
	}
	if u.Scheme == "http" && !privateHost(u.Hostname()) {
		return nil, errors.New("platform API must use HTTPS outside private networks")
	}
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	} else {
		copyClient := *client
		client = &copyClient
		if client.Timeout <= 0 {
			client.Timeout = 2 * time.Second
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Client{baseURL: u, token: token, http: client}, nil
}

func privateHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "localhost" || host == "platform" || host == "data-centre" ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func (c *Client) SetFeatureFlag(ctx context.Context, flag FeatureFlag) error {
	flag.Key = strings.TrimSpace(flag.Key)
	if !validKey(flag.Key) || len(flag.Value) == 0 || !json.Valid(flag.Value) {
		return errors.New("invalid platform feature flag")
	}
	body, err := json.Marshal(flag)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/v1/config/set", body, http.StatusNoContent, nil)
}

func (c *Client) GetPublicFeatureFlag(ctx context.Context, key string) (json.RawMessage, error) {
	key = strings.TrimSpace(key)
	if !validKey(key) {
		return nil, errors.New("invalid platform feature flag key")
	}
	var value json.RawMessage
	err := c.do(ctx, http.MethodGet, "/v1/config/"+url.PathEscape(key), nil, http.StatusOK, &value)
	if err != nil {
		return nil, err
	}
	if len(value) == 0 || !json.Valid(value) {
		return nil, errors.New("platform API returned invalid configuration JSON")
	}
	return value, nil
}

func (c *Client) PublishEvent(ctx context.Context, event Event) error {
	event.EventName = strings.TrimSpace(event.EventName)
	event.IdempotencyKey = strings.TrimSpace(event.IdempotencyKey)
	if event.EventName == "" || len(event.EventName) > 160 {
		return errors.New("invalid platform event name")
	}
	if event.IdempotencyKey != "" && !validIdempotencyKey(event.IdempotencyKey) {
		return errors.New("invalid platform event idempotency key")
	}
	if event.Properties == nil {
		event.Properties = map[string]any{}
	}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/v1/events", body, http.StatusNoContent, nil)
}

func (c *Client) PublishAudit(ctx context.Context, audit Audit) error {
	audit.Action = strings.TrimSpace(audit.Action)
	audit.ResourceType = strings.TrimSpace(audit.ResourceType)
	audit.ResourceID = strings.TrimSpace(audit.ResourceID)
	if audit.Action == "" || len(audit.Action) > 160 ||
		audit.ResourceType == "" || len(audit.ResourceType) > 160 || audit.ResourceID == "" {
		return errors.New("invalid platform audit record")
	}
	if audit.Metadata == nil {
		audit.Metadata = map[string]any{}
	}
	body, err := json.Marshal(audit)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/v1/audit", body, http.StatusNoContent, nil)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, expectedStatus int, result any) error {
	if c == nil || c.baseURL == nil || c.http == nil {
		return errors.New("platform API is not configured")
	}
	target := *c.baseURL
	relative, err := url.Parse(path)
	if err != nil || relative.IsAbs() || relative.Host != "" {
		return errors.New("invalid platform API path")
	}
	target.Path = strings.TrimRight(target.Path, "/") + relative.Path
	target.RawQuery = relative.RawQuery
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Testagram-API-Version", "1")
	req.Header.Set("X-Request-ID", requestID())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("platform API request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return errors.New("platform API response could not be read within its size limit")
	}
	if resp.StatusCode != expectedStatus {
		return fmt.Errorf("platform API returned unexpected HTTP status %d", resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(data, result); err != nil {
		return errors.New("platform API returned invalid JSON")
	}
	return nil
}

func validIdempotencyKey(key string) bool {
	if key == "" || len(key) > 160 {
		return false
	}
	for _, r := range key {
		if !(r == '-' || r == '_' || r == '.' || r == ':' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func validKey(key string) bool {
	if key == "" || len(key) > 160 {
		return false
	}
	for _, r := range key {
		if !(r == '-' || r == '_' || r == '.' || r == ':' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func requestID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fmt.Sprintf("platform-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(id[:])
}
