package main

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/realtime"
)

func callTransportConfiguration(subject string, now time.Time) (string, []map[string]any, error) {
	publicRaw := strings.TrimSpace(os.Getenv("REALTIME_PUBLIC_URL"))
	publicURL, err := url.Parse(publicRaw)
	if err != nil || publicURL.Scheme != "https" || publicURL.Host == "" || publicURL.User != nil || publicURL.RawQuery != "" || publicURL.Fragment != "" {
		return "", nil, errors.New("secure realtime public URL is not configured")
	}
	basePath := strings.TrimRight(publicURL.EscapedPath(), "/")
	websocketBase := "wss://" + publicURL.Host + basePath

	turnSecret := strings.TrimSpace(os.Getenv("TURN_SHARED_SECRET"))
	turnRaw := strings.Split(strings.TrimSpace(os.Getenv("TURN_URLS")), ",")
	turnURLs := make([]string, 0, len(turnRaw))
	for _, raw := range turnRaw {
		value := strings.TrimSpace(raw)
		if value == "" { continue }
		u, parseErr := url.Parse(value)
		if parseErr != nil || (u.Scheme != "turn" && u.Scheme != "turns") || u.Host == "" || u.User != nil || u.Fragment != "" {
			return "", nil, errors.New("TURN_URLS contains an invalid TURN endpoint")
		}
		turnURLs = append(turnURLs, value)
	}
	if len(turnURLs) == 0 {
		return "", nil, errors.New("at least one TURN endpoint is required")
	}
	username, credential, err := realtime.TURNRESTCredentials(subject, turnSecret, now, 10*time.Minute)
	if err != nil { return "", nil, err }

	iceServers := make([]map[string]any, 0, 2)
	stunURLs := make([]string, 0)
	for _, raw := range strings.Split(strings.TrimSpace(os.Getenv("STUN_URLS")), ",") {
		value := strings.TrimSpace(raw)
		if value == "" { continue }
		u, parseErr := url.Parse(value)
		if parseErr != nil || u.Scheme != "stun" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return "", nil, errors.New("STUN_URLS contains an invalid STUN endpoint")
		}
		stunURLs = append(stunURLs, value)
	}
	if len(stunURLs) > 0 { iceServers = append(iceServers, map[string]any{"urls": stunURLs}) }
	iceServers = append(iceServers, map[string]any{
		"urls": turnURLs, "username": username, "credential": credential, "credentialType": "password",
	})
	return websocketBase, iceServers, nil
}
