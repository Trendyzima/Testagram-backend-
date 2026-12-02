package videoclient

import (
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

// ErrResponseCommitted means an HLS response has started and must not be replaced with a JSON error body.
var ErrResponseCommitted = errors.New("video response already committed")

const maxVideoSegmentBytes = 256 << 20
const maxVideoPosterBytes = 32 << 20

type Client struct {
	baseURL *url.URL
	http    *http.Client
}

func New(baseURL string, client *http.Client) (*Client, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("Data Centre video API URL must be an absolute HTTP(S) origin")
	}
	if !privateServiceHost(u.Hostname()) {
		return nil, errors.New("Data Centre video API must resolve to a private service host")
	}
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				Proxy:                 nil,
				MaxIdleConns:          32,
				MaxIdleConnsPerHost:   8,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	} else {
		copyClient := *client
		copyClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &copyClient
	}
	return &Client{baseURL: u, http: client}, nil
}

func privateServiceHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" || host == "video" || strings.HasSuffix(host, ".internal") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// Proxy forwards only fixed Backend-selected /v1/video paths. It forwards the
// validated native user token so the private Data Centre service can recheck
// the account/session against its own PostgreSQL connection.
func validPosterCDNRedirect(raw, cdnBaseURL string) bool {
	location, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || location.Scheme != "https" || location.Host == "" || location.User != nil || location.RawQuery != "" || location.Fragment != "" {
		return false
	}
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(cdnBaseURL), "/"))
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return false
	}
	if !strings.EqualFold(location.Host, base.Host) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(location.Path, "/v1/"), "/")
	if len(parts) != 3 || location.Path != "/v1/"+strings.Join(parts, "/") || parts[0] != "users" || len(parts[1]) < 8 || len(parts[1]) > 128 || len(parts[2]) != 32 {
		return false
	}
	for _, c := range parts[2] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (c *Client) Proxy(w http.ResponseWriter, r *http.Request, path, userToken string) error {
	return c.proxy(w, r, path, userToken, "")
}

func (c *Client) ProxyPoster(w http.ResponseWriter, r *http.Request, path, cdnBaseURL string) error {
	return c.proxy(w, r, path, "", cdnBaseURL)
}

func (c *Client) proxy(w http.ResponseWriter, r *http.Request, path, userToken, cdnBaseURL string) error {
	if c == nil || c.baseURL == nil || c.http == nil {
		return errors.New("Data Centre video API is not configured")
	}
	if !strings.HasPrefix(path, "/v1/") || strings.Contains(path, "..") || strings.ContainsAny(path, "\r\n") {
		return errors.New("invalid Data Centre video API path")
	}
	userToken = strings.TrimSpace(userToken)
	if strings.ContainsAny(userToken, "\r\n") {
		return errors.New("invalid native user token")
	}
	target := *c.baseURL
	target.Path = path
	target.RawPath = ""
	if strings.Contains(path, "/hls/") {
		target.RawQuery = r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
	if err != nil {
		return fmt.Errorf("build Data Centre video request: %w", err)
	}
	req.ContentLength = r.ContentLength
	if userToken != "" {
		req.Header.Set("Authorization", "Bearer "+userToken)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Testagram-API-Version", "1")
	if contentType := strings.TrimSpace(r.Header.Get("Content-Type")); contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if requestID := strings.TrimSpace(r.Header.Get("X-Request-ID")); requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	for _, header := range []string{"Range", "If-Range", "X-Playback-Session"} {
		if value := strings.TrimSpace(r.Header.Get(header)); value != "" {
			req.Header.Set(header, value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Data Centre video request failed: %w", err)
	}
	defer resp.Body.Close()
	if strings.HasSuffix(path, "/poster") && resp.StatusCode == http.StatusOK {
		if resp.ContentLength > maxVideoPosterBytes {
			return errors.New("Data Centre video poster exceeds the 32 MiB limit")
		}
		for _, header := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified"} {
			if value := resp.Header.Get(header); value != "" {
				w.Header().Set(header, value)
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if value := resp.Header.Get("Cache-Control"); value != "" {
			w.Header().Set("Cache-Control", value)
		} else {
			w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=300")
		}
		w.WriteHeader(resp.StatusCode)
		written, copyErr := io.Copy(w, io.LimitReader(resp.Body, maxVideoPosterBytes))
		if copyErr != nil {
			return fmt.Errorf("%w: poster stream failed: %v", ErrResponseCommitted, copyErr)
		}
		if resp.ContentLength >= 0 && written != resp.ContentLength {
			return fmt.Errorf("%w: poster body ended before Content-Length", ErrResponseCommitted)
		}
		if resp.ContentLength < 0 && written == maxVideoPosterBytes {
			var probe [1]byte
			if n, probeErr := io.ReadFull(resp.Body, probe[:]); n > 0 {
				return fmt.Errorf("%w: poster exceeds 32 MiB limit", ErrResponseCommitted)
			} else if probeErr != nil && !errors.Is(probeErr, io.EOF) {
				return fmt.Errorf("%w: poster stream limit check failed: %v", ErrResponseCommitted, probeErr)
			}
		}
		return nil
	}
	if resp.StatusCode == http.StatusTemporaryRedirect && strings.HasSuffix(path, "/poster") && cdnBaseURL != "" {
		if !validPosterCDNRedirect(resp.Header.Get("Location"), cdnBaseURL) {
			return errors.New("Data Centre poster redirect is not an approved CDN object URL")
		}
		w.Header().Set("Location", resp.Header.Get("Location"))
		w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=300")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return nil
	}
	if resp.StatusCode == http.StatusTemporaryRedirect && strings.HasSuffix(path, "/manifest") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/videos/"), "/manifest")
		location, parseErr := url.Parse(resp.Header.Get("Location"))
		if parseErr != nil || location.IsAbs() || location.Host != "" || location.Fragment != "" ||
			location.Path != "/v1/videos/"+id+"/hls/master.m3u8" ||
			location.Query().Get("token") == "" || len(location.Query()) != 1 {
			return errors.New("Data Centre video manifest redirect is not an approved signed HLS location")
		}
		w.Header().Set("Location", "/api/video/uploads/"+id+"/hls/master.m3u8?token="+url.QueryEscape(location.Query().Get("token")))
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return nil
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return errors.New("Data Centre video API redirects are not accepted")
	}
	if strings.Contains(path, "/hls/") {
		if resp.ContentLength > maxVideoSegmentBytes {
			return errors.New("Data Centre video segment exceeds the 256 MiB limit")
		}
		for _, header := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
			if value := resp.Header.Get(header); value != "" {
				w.Header().Set(header, value)
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if cacheControl := resp.Header.Get("Cache-Control"); cacheControl != "" {
			w.Header().Set("Cache-Control", cacheControl)
		} else if strings.HasSuffix(path, ".m3u8") {
			w.Header().Set("Cache-Control", "private, no-store")
		} else {
			w.Header().Set("Cache-Control", "private, max-age=300")
		}
		w.WriteHeader(resp.StatusCode)
		written, copyErr := io.Copy(w, io.LimitReader(resp.Body, maxVideoSegmentBytes))
		if copyErr != nil {
			return fmt.Errorf("%w: upstream HLS stream failed: %v", ErrResponseCommitted, copyErr)
		}
		if resp.ContentLength >= 0 && written != resp.ContentLength {
			return fmt.Errorf("%w: upstream HLS body ended before Content-Length", ErrResponseCommitted)
		}
		if resp.ContentLength < 0 && written == maxVideoSegmentBytes {
			// Probe one byte without forwarding it. This enforces the cap for
			// chunked/unknown-length responses without leaking byte 256 MiB + 1.
			var probe [1]byte
			n, probeErr := io.ReadFull(resp.Body, probe[:])
			if n > 0 {
				return fmt.Errorf("%w: upstream HLS body exceeds the 256 MiB limit", ErrResponseCommitted)
			}
			if probeErr != nil && !errors.Is(probeErr, io.EOF) {
				return fmt.Errorf("%w: failed while checking HLS stream limit: %v", ErrResponseCommitted, probeErr)
			}
		}
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return errors.New("Data Centre video API returned an invalid or oversized response")
	}
	if contentType := resp.Header.Get("Content-Type"); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if cacheControl := resp.Header.Get("Cache-Control"); cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
	return nil
}
